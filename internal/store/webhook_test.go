package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebhookBatch(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dlish.db")
	s, err := Open(ctx, path, "/media")
	must(t, err)
	defer func() { must(t, s.Close()) }()
	restart := func() {
		must(t, s.Close())
		s, err = Open(ctx, path, "/media")
		must(t, err)
	}
	fail := func(id string) {
		enqueue(t, s, addItem(t, s, id, boxingDay).ID, "example.test")
		must(t, s.FailJob(ctx, claim(t, s), Failure{Text: "Needs a person."}))
	}
	fail("old")
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Format: "json", Problems: true, Videos: true}))
	h, err := s.Webhook(ctx)
	must(t, err)
	now := time.Now().Add(time.Hour)
	next := func(want int) Notice {
		t.Helper()
		n, e := s.NextNotice(ctx, h, now)
		must(t, e)
		if n.Count != want {
			t.Fatalf("got %+v, want %d", n, want)
		}
		return n
	}
	must(t, s.ImportOne(ctx, importFilm(t, s, "archive")))
	next(0)
	for i := range 80 {
		fail(fmt.Sprint(i))
	}
	var first int64
	must(t, s.db.QueryRow("SELECT min(created) FROM notice").Scan(&first))
	early, err := s.NextNotice(ctx, h, time.Unix(first+29, 0))
	must(t, err)
	if early.Count != 0 {
		t.Fatal("sent before gathering", early)
	}
	restart()
	batch := next(80)
	if batch.Event != "problem" {
		t.Fatal(batch)
	}
	fail("during")
	must(t, s.FinishNotice(ctx, h, batch, "", now))
	restart()
	next(0)
	now = now.Add(15 * time.Minute)
	last := next(1)
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute} {
		if last.Attempts != i {
			t.Fatal(last)
		}
		must(t, s.FinishNotice(ctx, h, last, "HTTP 503", now))
		restart()
		now = now.Add(wait - time.Second)
		next(0)
		now = now.Add(time.Second)
		last = next(1)
	}
	must(t, s.FinishNotice(ctx, h, last, "HTTP 503", now))
	restart()
	next(0)
	h, err = s.Webhook(ctx)
	must(t, err)
	if !strings.Contains(h.Failure, "hour") {
		t.Error("missing hourly retry warning", h.Failure)
	}
	for range 2 {
		now = now.Add(time.Hour - time.Second)
		next(0)
		now = now.Add(time.Second)
		last = next(1)
		must(t, s.FinishNotice(ctx, h, last, "HTTP 503", now))
		restart()
	}
}

func TestWebhookTransitions(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, _ := addShow(t, s, films, true, nil)
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Format: "json", Problems: true, Videos: true, Disks: "[]"}))
	now := time.Now().Add(time.Hour)
	next := func(event string, count int) {
		t.Helper()
		h, err := s.Webhook(ctx)
		must(t, err)
		n, err := s.NextNotice(ctx, h, now)
		must(t, err)
		if n.Event != event || n.Count != count {
			t.Fatalf("got %+v, want %d %s", n, count, event)
		}
		if count > 0 {
			must(t, s.FinishNotice(ctx, h, n, "", now))
		}
	}
	disk := func(ids string) {
		h, err := s.Webhook(ctx)
		must(t, err)
		must(t, s.NoticeDisks(ctx, h, ids))
	}
	problem := func(text string) {
		for range 2 {
			_, err := s.RecordCheck(ctx, show.ID, Check{Problem: text}, func(Show) Route { return Route{LibraryID: 2} })
			must(t, err)
		}
		must(t, s.SetSetting(ctx, "ytdlp_problem", text))
	}
	change(t, s, "INSERT INTO refile(item_id,title,plan) VALUES(1,'Film',x'00')")
	job := enqueue(t, s, addItem(t, s, "failed", boxingDay).ID, "example.test")
	for i := range 2 {
		problem("problem")
		disk("[1]")
		must(t, s.DeferMove(ctx, 1, "paused"))
		must(t, s.FailJob(ctx, claim(t, s), Failure{Text: "Failed."}))
		if i == 0 {
			next("problem", 5)
		} else {
			next("", 0)
		}
		must(t, s.RetryMoves(ctx, true))
		must(t, s.RetryJob(ctx, job.ID))
	}
	problem("")
	disk("[]")
	problem("again")
	disk("[1]")
	now = now.Add(15 * time.Minute)
	next("problem", 3)
	change(t, s, "UPDATE job SET state='done' WHERE id=?", job.ID)
	next("video", 1)
	next("", 0)
}

func TestWebhookChoices(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	h := Webhook{Address: "https://example.test/first", Format: "json", Problems: true}
	must(t, s.SaveWebhook(ctx, h))
	job := enqueue(t, s, addItem(t, s, "one", boxingDay).ID, "example.test")
	change(t, s, "UPDATE job SET state='done' WHERE id=?", job.ID)
	must(t, s.SetSetting(ctx, "ytdlp_problem", "check failed"))
	h, err := s.Webhook(ctx)
	must(t, err)
	now := time.Now().Add(time.Hour)
	n, err := s.NextNotice(ctx, h, now)
	must(t, err)
	if n.Event != "problem" || n.Count != 1 {
		t.Fatal(n)
	}
	h.Address = "https://example.test/second"
	h.Problems = false
	must(t, s.SaveWebhook(ctx, h))
	must(t, s.SetSetting(ctx, "ytdlp_problem", ""))
	must(t, s.SetSetting(ctx, "ytdlp_problem", "check failed again"))
	h, err = s.Webhook(ctx)
	must(t, err)
	n, err = s.NextNotice(ctx, h, now)
	must(t, err)
	if n.Count != 0 {
		t.Fatal("forwarded old or disabled messages", n)
	}
}

func TestWebhookUpgrade(t *testing.T) {
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3},
		[2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql"}, [2]string{"0006_deleting.sql", step6},
		[2]string{"0007_subtitles.sql"}, [2]string{"0008_refile.sql", `
			UPDATE job SET state='needs_user' WHERE id=1;
			INSERT INTO job(item_id,kind,state,priority,site,attempt,run_after,error_class,error_text,error_detail,ytdlp_version,created_at,updated_at)
				VALUES(4,'download','needs_user',-1,'example.test',0,0,'members_only','','','',1,1);
			UPDATE show SET problem='offline';
			INSERT INTO setting VALUES('ytdlp_problem','failed');
			INSERT INTO refile(item_id,title,plan,retry_at) VALUES(1,'Film',x'00',1);
			PRAGMA user_version=8;`})
	ctx := t.Context()
	var seeded int
	must(t, s.db.QueryRow("SELECT count(*) FROM notified_job").Scan(&seeded))
	if seeded != 1 {
		t.Fatal("expected only the actionable job", seeded)
	}
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Format: "json", Problems: true, Videos: true}))
	change(t, s, "UPDATE job SET state='queued' WHERE id=1; UPDATE job SET state='needs_user' WHERE id=1; UPDATE show SET problem='still offline'")
	must(t, s.SetSetting(ctx, "ytdlp_problem", "still failed"))
	must(t, s.RetryMoves(ctx, true))
	must(t, s.DeferMove(ctx, 1, "still paused"))
	h, err := s.Webhook(ctx)
	must(t, err)
	n, err := s.NextNotice(ctx, h, time.Now().Add(time.Hour))
	must(t, err)
	if n.Count != 0 {
		t.Fatal("announced existing problems", n)
	}
}

func TestWebhookTrickle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dlish.db")
	s, err := Open(ctx, path, "/media")
	must(t, err)
	defer func() { must(t, s.Close()) }()
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Problems: true, Videos: true}))
	h, err := s.Webhook(ctx)
	must(t, err)
	start := time.Now().Truncate(time.Second)
	var messages, total int
	for sec := 0; sec <= 3630; sec += 15 {
		now := start.Add(time.Duration(sec) * time.Second)
		if sec == 1800 {
			must(t, s.Close())
			s, err = Open(ctx, path, "/media")
			must(t, err)
			h, err = s.Webhook(ctx)
			must(t, err)
		}
		if sec < 3600 && sec%45 == 0 {
			enqueue(t, s, addItem(t, s, fmt.Sprintf("clip-%02d", sec/45), boxingDay).ID, "example.test")
			must(t, s.FailJob(ctx, claim(t, s), Failure{Text: "Needs a person."}))
			change(t, s, "UPDATE notice SET created=? WHERE id=(SELECT max(id) FROM notice)", now.Unix())
		}
		n, err := s.NextNotice(ctx, h, now)
		must(t, err)
		if n.Count == 0 {
			continue
		}
		if sec != 30+900*messages {
			t.Errorf("send %d at %ds", messages+1, sec)
		}
		if n.Count > 5 && (!strings.Contains(strings.Join(n.Messages, " "), fmt.Sprintf("clip-%02d", total+4)) || strings.Contains(strings.Join(n.Messages, " "), fmt.Sprintf("clip-%02d", total+5))) {
			t.Fatal(n)
		}
		messages++
		total += n.Count
		must(t, s.FinishNotice(ctx, h, n, "", now))
	}
	if messages > 5 || total != 80 {
		t.Fatalf("%d messages, %d failures", messages, total)
	}
}

func TestWebhookSolved(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, _ := addShow(t, s, films, true, nil)
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Problems: true, Disks: "[]"}))
	h, err := s.Webhook(ctx)
	must(t, err)
	for _, state := range []string{"cancelled", "done"} {
		job := enqueue(t, s, addItem(t, s, state, boxingDay).ID, "example.test")
		must(t, s.FailJob(ctx, claim(t, s), Failure{Text: "Failed."}))
		change(t, s, "UPDATE job SET state=? WHERE id=?", state, job.ID)
	}
	_, err = s.RecordCheck(ctx, show.ID, Check{Problem: "offline", NeedsUser: true}, func(Show) Route { return Route{LibraryID: 2} })
	must(t, err)
	change(t, s, "UPDATE show SET problem='' WHERE id=?", show.ID)
	change(t, s, "INSERT INTO refile(item_id,title,plan) VALUES(1,'Film',x'00')")
	must(t, s.DeferMove(ctx, 1, "paused"))
	change(t, s, "UPDATE refile SET outcome='moved' WHERE seq=1")
	must(t, s.SetSetting(ctx, "ytdlp_problem", "broken"))
	must(t, s.SetSetting(ctx, "ytdlp_problem", ""))
	must(t, s.NoticeDisks(ctx, h, "[1]"))
	h.Disks = "[1]"
	must(t, s.NoticeDisks(ctx, h, "[]"))
	n, err := s.NextNotice(ctx, h, time.Now().Add(time.Hour))
	must(t, err)
	if n.Count != 0 {
		t.Fatal("reported resolved problems", n)
	}
}

func TestWebhookSeparateWaits(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test/one", Problems: true, Videos: true}))
	now := time.Now().Add(time.Hour)
	add := func(event string) {
		change(t, s, "INSERT INTO notice(event,message,created) VALUES(?,?,?)", event, "test", now.Unix()-30)
	}
	send := func(want string, count int) {
		t.Helper()
		h, err := s.Webhook(ctx)
		must(t, err)
		n, err := s.NextNotice(ctx, h, now)
		must(t, err)
		if n.Event != want || n.Count != count {
			t.Fatalf("got %+v, want %d %s", n, count, want)
		}
		if count > 0 {
			must(t, s.FinishNotice(ctx, h, n, "", now))
		}
	}
	add("video")
	send("video", 1)
	now = now.Add(time.Minute)
	add("video")
	add("problem")
	send("problem", 1)
	add("problem")
	send("", 0)
	now = now.Add(14 * time.Minute)
	add("video")
	send("video", 2)
	send("", 0)
	h, err := s.Webhook(ctx)
	must(t, err)
	h.Address = "https://example.test/two"
	must(t, s.SaveWebhook(ctx, h))
	add("video")
	send("video", 1)
	send("", 0)
}

func TestWebhookNoted(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	must(t, s.SaveWebhook(ctx, Webhook{Address: "https://example.test", Problems: true}))
	addShow(t, s, films, true, listed("members", "pasted", "login", "subtitles", "other"))
	change(t, s, "UPDATE job SET priority=-1")
	change(t, s, "UPDATE job SET priority=0 WHERE item_id=(SELECT id FROM item WHERE video_id='pasted')")
	change(t, s, "UPDATE job SET kind='subtitles' WHERE item_id=(SELECT id FROM item WHERE video_id='subtitles')")
	change(t, s, "UPDATE item SET show_id=NULL WHERE video_id='other'")
	change(t, s, "UPDATE job SET state='needs_user',error_class=CASE WHEN item_id=(SELECT id FROM item WHERE video_id='login') THEN 'needs_login' ELSE 'members_only' END")
	var noted, wrong, notices int
	must(t, s.db.QueryRow(`SELECT count(*) FILTER(WHERE `+isNoted+`),
 count(*) FILTER(WHERE (`+isNoted+`)=(id IN (SELECT id FROM notified_job))),
 (SELECT count(*) FROM notice) FROM job`).Scan(&noted, &wrong, &notices))
	if noted != 1 || wrong != 0 || notices != 4 {
		t.Fatal(noted, wrong, notices)
	}
}

func TestWebhookClock(t *testing.T) {
	s, _ := openTest(t)
	h, err := s.Webhook(t.Context())
	must(t, err)
	now := time.Now()
	future := now.AddDate(5, 0, 0).Unix()
	for _, field := range []string{"sent", "created", "retry"} {
		change(t, s, "DELETE FROM notice; DELETE FROM notice_sent")
		change(t, s, "INSERT INTO notice(event,message,created) VALUES('problem','a',?)", now.Unix()-60)
		if field == "sent" {
			change(t, s, "INSERT INTO notice_sent VALUES('problem',?)", future)
		} else {
			change(t, s, "UPDATE notice SET "+field+"=?", future)
		}
		n, err := s.NextNotice(t.Context(), h, now)
		must(t, err)
		if n.Count != 1 || n.Created > now.Unix() {
			t.Error(field, n)
		}
	}
}

func TestWebhookVideoFailure(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	h, err := s.Webhook(ctx)
	must(t, err)
	now := time.Now().Add(time.Hour)
	change(t, s, "INSERT INTO notice(event,message,attempts) VALUES('video','one',3)")
	n, err := s.NextNotice(ctx, h, now)
	must(t, err)
	must(t, s.FinishNotice(ctx, h, n, "HTTP 503", now))
	n, err = s.NextNotice(ctx, h, now.Add(2*time.Hour))
	must(t, err)
	h, err = s.Webhook(ctx)
	must(t, err)
	if n.Count != 0 || !strings.Contains(h.Failure, "Gave up") {
		t.Fatal(n, h.Failure)
	}
	change(t, s, "INSERT INTO notice(event,message) VALUES('video','two')")
	n, err = s.NextNotice(ctx, h, now)
	must(t, err)
	must(t, s.FinishNotice(ctx, h, n, "", now))
	h, err = s.Webhook(ctx)
	must(t, err)
	if h.Failure != "" {
		t.Fatal(h.Failure)
	}
}
