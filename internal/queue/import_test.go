package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func (w *world) putImport(name, data string) string {
	file := filepath.Join(w.library.Path, name)
	w.must(os.MkdirAll(filepath.Dir(file), 0755))
	w.must(os.WriteFile(file, []byte(data), 0600))
	return file
}

func (q *Queue) RecordImport(ctx context.Context, r ImportRow) string {
	return q.Importer(ctx, []ImportRow{r})(r)
}

func (w *world) scanImport() []ImportRow {
	rows, err := w.queue.ScanImport(w.t.Context(), w.library, "", "youtube", func(int) {})
	w.must(err)
	return rows
}

func TestImportOwnership(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	main := w.putImport("Clips/One.mp4", "movie")
	for _, suffix := range []string{".jpg", ".en.srt", ".nfo", ".info.json"} {
		data := "extra"
		if suffix == ".info.json" {
			data = `{"extractor_key":"Youtube","id":"one","title":"First","channel":"Films","channel_id":"UCfilms","filename":"../../outside","thumbnail":"https://example.test/a","cookies":"secret"}`
		}
		w.putImport("Clips/One"+suffix, data)
	}
	rows := w.scanImport()
	if len(rows) != 1 || rows[0].Problem != "" || rows[0].Record.Media.Thumbnail != "" {
		t.Fatal(rows)
	}
	if why := w.queue.RecordImport(ctx, rows[0]); why != "" {
		t.Fatal(why)
	}
	item, err := w.store.FindItem(ctx, "youtube", "one")
	w.must(err)
	if item.ShowID == 0 || item.State != model.ItemHave {
		t.Fatal(item)
	}
	show, err := w.store.GetShow(ctx, item.ShowID)
	w.must(err)
	if show.Subscribed {
		t.Fatal("subscribed")
	}
	files, err := w.store.ListFiles(ctx, item.ID)
	w.must(err)
	if len(files) != 5 {
		t.Fatal(files)
	}
	for _, f := range files {
		if !f.Found {
			t.Fatal(f)
		}
	}
	if w.scanImport()[0].Problem == "" {
		t.Fatal("offered a second copy")
	}
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	plan, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{item.ID}})
	w.must(err)
	if len(plan.Videos) != 1 || plan.Videos[0].Why == "" {
		t.Fatal(plan)
	}
	_, err = w.queue.Delete(ctx, item.ID)
	if err == nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(w.library.Path, f.Path)); err != nil {
			t.Fatal(f, err)
		}
	}
	data, err := os.ReadFile(main)
	w.must(err)
	if string(data) != "movie" {
		t.Fatal("changed video")
	}
}

func TestImportRebuild(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(ctx, w.library))
	name := "Films/Season 2025/S2025E122617"
	media := w.putImport(name+".mkv", "video")
	w.putImport(name+".nfo", `<episodedetails><title>Snow</title><showtitle>Films</showtitle><season>2025</season><episode>122617</episode><uniqueid type="youtube" default="true">snow</uniqueid></episodedetails>`)
	w.putImport("Films/tvshow.nfo", `<tvshow><title>Films</title><uniqueid type="Custom">youtube-UCfilms</uniqueid></tvshow>`)
	w.putImport("archive.txt", "youtube snow\nyoutube seen\ninvalid\n")
	rows := w.scanImport()
	if len(rows) != 4 || rows[0].Source != "dlish NFO" || rows[1].Problem == "" || rows[3].Problem == "" {
		t.Fatal(rows)
	}
	for _, i := range []int{0, 2} {
		if why := w.queue.RecordImport(ctx, rows[i]); why != "" {
			t.Fatal(why)
		}
	}
	item, err := w.store.FindItem(ctx, "youtube", "snow")
	w.must(err)
	if item.Episode != 122617 || item.SeriesKey != "youtube:channel:UCfilms" || item.Season != 2025 || item.ShowID == 0 {
		t.Fatal(item)
	}
	_, err = w.store.GetFiledShow(ctx, w.library.ID, item.SeriesKey)
	w.must(err)
	seen, err := w.store.FindItem(ctx, "youtube", "seen")
	w.must(err)
	if seen.State != model.ItemIgnored {
		t.Fatal(seen)
	}
	w.must(os.Rename(media, filepath.Join(w.library.Path, "New [snow].mkv")))
	w.must(w.store.MarkMissing(ctx, item.ID))
	row := w.scanImport()[0]
	if row.Record.Previous != item.ID || len(row.Record.Replaces) != 2 {
		t.Fatal(row)
	}
	if why := w.queue.RecordImport(ctx, row); why != "" {
		t.Fatal(why)
	}
	files, err := w.store.ListFiles(ctx, item.ID)
	w.must(err)
	if len(files) != 1 || files[0].Path != "New [snow].mkv" || !files[0].Found {
		t.Fatal(files)
	}
}

func TestImportBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	for _, bad := range []string{"../test", "/tmp", ".dlish", "sub/.hidden", "a/../b"} {
		if ValidFolder(bad) {
			t.Fatal(bad)
		}
	}
	w.putImport(".dlish/hidden [x].mp4", "video")
	w.putImport(".hide/hidden [x].mp4", "video")
	outside := t.TempDir()
	w.must(os.Symlink(outside, filepath.Join(w.library.Path, "link")))
	w.must(os.Symlink(filepath.Join(outside, "movie"), filepath.Join(w.library.Path, "sym [id].mp4")))
	if _, err := w.queue.ScanImport(ctx, w.library, "link", "", func(int) {}); err == nil {
		t.Fatal("followed link")
	}
	for _, base := range []string{"A [1]", "B [1]", "C", "D", "E", "F [2]"} {
		w.putImport(base+".mp4", "video")
	}
	w.putImport("C.info.json", "{")
	w.putImport("D.info.json", strings.Repeat("x", maxSidecar+1))
	w.putImport("E.info.json", `{"id":"bad\u0001id","extractor":"youtube"}`)
	w.putImport("F [2].en.srt", "hello")
	rows := w.scanImport()
	if len(rows) != 6 {
		t.Fatal(len(rows))
	}
	for _, i := range []int{1, 2, 3, 4} {
		if rows[i].Problem == "" {
			t.Fatal(rows[i])
		}
	}
	w.putImport("A [1].mp4", "changed")
	w.putImport("F [2].en.srt", "different")
	for _, i := range []int{0, 5} {
		if w.queue.RecordImport(ctx, rows[i]) == "" {
			t.Fatal("accepted change")
		}
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.queue.ScanImport(c, w.library, "", "", func(int) {}); err == nil {
		t.Fatal("ignored cancellation")
	}
}

// Pause between reads as a share might. The other scan and its commit
// must not need any lock held by the first one.
func TestImportStopAndRestart(t *testing.T) {
	w := newWorld(t)
	w.putImport("A [one].mp4", "one")
	w.putImport("B [two].mp4", "two videos")
	paused, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, err := w.queue.ScanImport(ctx, w.library, "", "youtube", func(n int) {
			if n == 1 {
				close(paused)
				<-release
			}
		})
		done <- err
	}()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("scan did not start")
	}
	rows := w.scanImport()
	why := w.queue.RecordImport(t.Context(), rows[0])
	cancel()
	close(release)
	if why != "" || <-done == nil {
		t.Fatal("second scan failed or first scan kept going", why)
	}
	if why = w.queue.RecordImport(ctx, rows[1]); why == "" {
		t.Fatal("recorded after stop")
	}
	w.must(w.store.Close())
	w.open(w.dir)
	rows = w.scanImport()
	if rows[0].Problem == "" || rows[1].Problem != "" {
		t.Fatal(rows)
	}
}

func TestImportUntrustedInfo(t *testing.T) {
	w := newWorld(t)
	w.putImport("Series/One.mp4", "one")
	name := w.putImport("Series/One.info.json", `{"extractor_key":"Youtube","id":"first","title":"One\u0000line","webpage_url":"https://www.youtube.com/watch?v=first&token=private","description":"word\u0002","artist":"bad\u0004name","_filename":"../../other","url":"file:///tmp/other","cookies":"secret"}`)
	w.putImport("Other [two].mp4", "two")
	rows, err := w.queue.ScanImport(t.Context(), w.library, "Series", "", func(int) {})
	w.must(err)
	if len(rows) != 1 || rows[0].Problem != "" {
		t.Fatal(rows)
	}
	m := rows[0].Record.Media
	if m.Title != "One line" || m.Description != "word " || m.Artist != "bad name" || strings.Contains(m.URL, "private") {
		t.Fatal(m)
	}
	before, err := os.Stat(name)
	w.must(err)
	data, err := os.ReadFile(name)
	w.must(err)
	w.must(os.WriteFile(name, []byte(strings.Replace(string(data), "first", "other", 1)), 0600))
	w.must(os.Chtimes(name, before.ModTime(), before.ModTime()))
	if why := w.queue.RecordImport(t.Context(), rows[0]); why == "" {
		t.Fatal("accepted different metadata with the same size and time")
	}
}

func TestImportPlaylist(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(ctx, w.library))
	w.putImport("Routes/tvshow.nfo", `<tvshow><title>Routes</title><uniqueid type="Custom">youtube-PLroutes</uniqueid></tvshow>`)
	for i, name := range []string{"North", "South"} {
		base := "Routes/Season 01/" + name
		w.putImport(base+".mp4", "video")
		w.putImport(base+".info.json", fmt.Sprintf(`{"extractor_key":"Youtube","id":%q,"title":%q,"channel":%q,"channel_id":"UC%d"}`, name, name, name, i))
		w.putImport(base+".nfo", fmt.Sprintf(`<episodedetails><title>%s</title><showtitle>Routes</showtitle><season>1</season><episode>%d</episode><uniqueid type="youtube" default="true">%s</uniqueid></episodedetails>`, name, i+1, name))
		for _, ext := range []string{".mp4", ".info.json", ".nfo"} {
			at := time.Unix(int64(10*i), 0)
			w.must(os.Chtimes(filepath.Join(w.library.Path, base+ext), at, at))
		}
	}
	rows := w.scanImport()
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	var showID int64
	for _, row := range rows {
		if why := w.queue.RecordImport(ctx, row); why != "" {
			t.Fatal(why)
		}
		item, err := w.store.FindItem(ctx, "youtube", row.Record.Media.ID)
		w.must(err)
		show, err := w.store.GetShow(ctx, item.ShowID)
		w.must(err)
		if show.Listing.Title != "Routes" || show.Listing.Source != model.SourcePlaylist || showID != 0 && showID != item.ShowID || item.SeriesKey != "youtubetab:playlist:PLroutes" {
			t.Fatal(item, show)
		}
		files, err := w.store.ListFiles(ctx, item.ID)
		w.must(err)
		if len(files) != 3 {
			t.Fatal("shared file was adopted", files)
		}
		showID = item.ShowID
	}
}

func TestImportOverlap(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		w := newWorld(t)
		ctx := t.Context()
		outer := w.another(filepath.Join(w.library.Path, "Clips"), "")
		w.putImport("Ferry [one].mp4", "movie")
		w.queue.sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
		scan := func() []ImportRow {
			rows, err := w.queue.ScanImport(ctx, outer, "", "vimeo", func(int) {})
			w.must(err)
			pair := []ImportRow{rows[0], w.scanImport()[0]}
			if reverse {
				pair[0], pair[1] = pair[1], pair[0]
			}
			return pair
		}
		pair := scan()
		if why := w.queue.RecordImport(ctx, pair[0]); why != "" {
			t.Fatal(why)
		}
		if why := w.queue.RecordImport(ctx, pair[1]); !strings.Contains(why, "Ferry") {
			t.Errorf("agreement: %q", why)
		}
		if why := scan()[1].Problem; !strings.Contains(why, "Ferry") {
			t.Errorf("preview: %q", why)
		}
	}
}

func TestImportSharedAndEmpty(t *testing.T) {
	w := newWorld(t)
	w.putImport("Empty [zero].mp4", "")
	for _, base := range []string{"poster", "Fanart"} {
		w.putImport(base+".mp4", base)
		w.putImport(base+".info.json", fmt.Sprintf(`{"extractor":"youtube","id":%q}`, base))
		w.putImport(base+".jpg", "show")
	}
	rows := w.scanImport()
	if rows[0].Problem == "" {
		t.Error("offered empty media")
	}
	for _, r := range rows[1:] {
		if len(r.Record.Files) != 2 || r.Problem != "" {
			t.Error(r.Path, r.Record.Files, r.Problem)
		}
	}
}

func TestImportFolders(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(ctx, w.library))
	w.putImport("Taken/Season 01/One.mp4", "movie")
	w.putImport("Taken/Season 01/One.info.json", `{"extractor":"youtube","id":"one","channel_id":"UCfilms","channel":"Films"}`)
	_, err := w.store.ClaimShowFolder(ctx, w.library.ID, "other", []string{"Taken"})
	w.must(err)
	for _, r := range w.scanImport() {
		if !strings.Contains(r.Problem, "folder") {
			t.Error(r.Path, r.Problem)
		}
	}
}

func TestImportNestedShow(t *testing.T) {
	for _, folder := range []string{"Show/2024", "YouTube/Show", "Show Two.", "TV/Show/Season 01"} {
		t.Run(folder, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			w.library.Layout = model.LayoutShow
			w.must(w.store.UpdateLibrary(ctx, w.library))
			w.putImport(folder+"/One.mp4", "video")
			w.putImport(folder+"/One.info.json", `{"extractor":"youtube","id":"one","channel_id":"UCfilms","channel":"Films"}`)
			r := w.scanImport()[0]
			if why := w.queue.RecordImport(ctx, r); why != "" {
				t.Fatal(r.Problem, why)
			}
			item, err := w.store.FindItem(ctx, "youtube", "one")
			w.must(err)
			if item.SeriesKey != "" || item.ShowID == 0 || r.Record.Folder != "" {
				t.Fatal(item)
			}
			if _, err := w.store.ShowFolder(ctx, store.ShowPlace{LibraryID: w.library.ID, SeriesKey: "youtube:channel:UCfilms"}); !errors.Is(err, store.ErrNotFound) {
				t.Fatal(err)
			}
			m := item.Media
			m.ID = "next"
			next, err := w.queue.Add(ctx, m, store.Route{LibraryID: w.library.ID}, 0, false)
			w.must(err)
			req, err := w.queue.reserve(ctx, next, w.library)
			w.must(err)
			job, err := w.store.ClaimJob(ctx, time.Minute, "", store.Skip{})
			w.must(err)
			dir, err := filing.PrepareStaging(w.library, job.ID, m)
			w.must(err)
			w.must(os.WriteFile(filepath.Join(dir, "media.mp4"), []byte("next episode"), 0600))
			_, err = filing.Apply(ctx, job.ID, req, w.store.FilingJournal(job))
			w.must(err)
		})
	}
}

func TestImportClock(t *testing.T) {
	w := newWorld(t)
	w.queue.moveDisk.ShareClock = func(int) bool { return true }
	name := w.putImport("A [one].mp4", "video")
	row := w.scanImport()[0]
	for _, delta := range []time.Duration{3 * time.Second, 2 * time.Second} {
		stamp := row.Record.Files[0].ModifiedAt.Add(delta)
		w.must(os.Chtimes(name, stamp, stamp))
		why := w.queue.RecordImport(t.Context(), row)
		if (why == "") != (delta == 2*time.Second) {
			t.Fatal(delta, why)
		}
	}
	item, err := w.store.FindItem(t.Context(), "youtube", "one")
	w.must(err)
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	info, err := os.Stat(name)
	w.must(err)
	if files[0].ModifiedAt.UnixMilli() != info.ModTime().UnixMilli() {
		t.Fatal(files)
	}
}

func TestImportPendingNames(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.putImport("Clip [one].mp4", "video")
	w.putImport("Clip [one].jpg", "art")
	row := w.scanImport()[0]
	item := w.add(w.fake.Video("example.test", "other", nil))
	job, err := w.store.ClaimJob(ctx, time.Minute, "", store.Skip{})
	w.must(err)
	journal := []byte(fmt.Sprintf(`{"library_id":%d,"moves":[{"to":"CLIP [one].jpg"}]}`, w.library.ID))
	w.must(w.store.FilingJournal(job).Save(ctx, journal))
	if why := w.queue.RecordImport(ctx, row); why == "" || !strings.Contains(why, item.Media.Title) {
		t.Fatal(why)
	}
	_, err = w.store.AllocateEpisodes(ctx, "show", false, []int64{item.ID})
	w.must(err)
	w.must(w.store.CompleteJob(ctx, job, w.library.ID, nil, store.File{LibraryID: w.library.ID, Path: "Clip [one].jpg", Size: 3, Kind: "artwork"}))
	if why := w.scanImport()[0].Problem; !strings.Contains(why, "show") {
		t.Fatal(why)
	}
	w.putImport("Next [two].mp4", "longer video")
	plan, err := json.Marshal(moveSpec{Transfers: []filing.Transfer{{To: "Next [two].mp4"}}})
	w.must(err)
	w.must(w.store.BeginMove(ctx, []store.MoveWork{{ID: item.ID, Title: "Moving", Source: w.library.ID, Target: w.library.ID, Plan: plan}}))
	if why := w.scanImport()[1].Problem; !strings.Contains(why, "Moving") {
		t.Fatal(why)
	}
}

func TestImportArchiveReadOnce(t *testing.T) {
	w := newWorld(t)
	name := w.putImport("archive.txt", "#"+strings.Repeat(" ", maxSidecar-100)+"\nyoutube one\nyoutube two\n")
	rows := w.scanImport()
	if len(rows) != 2 || !rows[0].stamps[0].verify() {
		t.Fatal("missing archive")
	}
	w.must(os.Remove(name))
	if !rows[1].stamps[0].verify() {
		t.Fatal("read the same archive twice")
	}
	if w.queue.RecordImport(t.Context(), rows[1]) == "" {
		t.Fatal("skipped the file check")
	}
}

func TestImportDirectoryBudget(t *testing.T) {
	w := newWorld(t)
	w.putImport("A [one].srt", "captions")
	root, err := filing.OpenArchive(w.library)
	w.must(err)
	defer func() { _ = root.Close() }()
	budget := 1
	if _, err = readNames(t.Context(), root, ".", &budget); !errors.Is(err, errImportTooLarge) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = readNames(ctx, root, "gone", &budget); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestImportRecordedNameChangedSize(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	outer := w.another(filepath.Join(w.library.Path, "Clips"), "")
	w.putImport("Ferry [one].mp4", "movie")
	if why := w.queue.RecordImport(ctx, w.scanImport()[0]); why != "" {
		t.Fatal(why)
	}
	w.putImport("Ferry [one].mp4", "larger movie")
	w.putImport("archive.txt", strings.Repeat("x", maxSidecar+1))
	rows, err := w.queue.ScanImport(ctx, outer, "", "vimeo", func(int) {})
	w.must(err)
	if !strings.Contains(rows[0].Problem, "Ferry") {
		t.Fatal("offered the recorded path again")
	}
}

func TestImportMayBeAnotherFile(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.shareImport("Ferry [one].mp4", "movie")
	if why := w.queue.RecordImport(ctx, w.scanImport()[0]); why != "" {
		t.Fatal(why)
	}
	w.shareImport("Trip [two].mp4", "movie")
	if why := w.scanImport()[1].Problem; !strings.Contains(why, "Ferry") {
		t.Fatal(why)
	}
}

func TestImportBatchOwners(t *testing.T) {
	w := newWorld(t)
	w.shareImport("First [a].mp4", "video")
	w.shareImport("Second [b].mp4", "video")
	rows := w.scanImport()
	if !strings.Contains(rows[1].Problem, "First") {
		t.Error("preview missed duplicate video")
	}
	rows[1].Problem = "" // Also check agreement independently.
	record := w.queue.Importer(t.Context(), rows)
	if why := record(rows[0]); why != "" {
		t.Fatal(why)
	}
	if why := record(rows[1]); !strings.Contains(why, "First") {
		t.Fatal(why)
	}
}

func TestImportBesideFiling(t *testing.T) {
	for _, replan := range []bool{false, true} {
		w := newWorld(t)
		ctx := t.Context()
		for i := range 20 {
			w.putImport(fmt.Sprintf("Trip [%02d].mp4", i), strings.Repeat("x", i+1))
		}
		rows := w.scanImport()
		item := w.add(w.fake.Video("example.test", "other", nil))
		job, err := w.store.ClaimJob(ctx, time.Minute, "", store.Skip{})
		w.must(err)
		save := func(name string) {
			w.must(w.store.FilingJournal(job).Save(ctx, []byte(fmt.Sprintf(`{"library_id":%d,"moves":[{"to":%q}]}`, w.library.ID, name))))
		}
		if replan {
			save("TRIP [11].mp4")
		}
		record := w.queue.Importer(ctx, rows)
		for i, row := range rows {
			if i == 1 && !replan {
				save("Elsewhere.mp4")
			}
			if i == 10 {
				save("TRIP [10].mp4")
			}
			why := record(row)
			if i == 10 {
				if why == "" || !strings.Contains(why, item.Media.Title) {
					t.Errorf("replan %t, conflicting destination: %q", replan, why)
				}
			} else if why != "" {
				t.Errorf("replan %t, unrelated row %d: %s", replan, i, why)
			}
		}
		n, err := w.store.CountItems(ctx, store.ItemQuery{States: []model.ItemState{model.ItemHave}})
		w.must(err)
		if n != 19 {
			t.Fatalf("replan %t, recorded %d of 19 unrelated videos", replan, n)
		}
	}
}

func (w *world) shareImport(name, data string) {
	w.queue.sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	at := time.Unix(1700000000, 0)
	w.must(os.Chtimes(w.putImport(name, data), at, at))
}

func TestImportShareShows(t *testing.T) {
	for _, together := range []bool{true, false} {
		w := newWorld(t)
		ctx := t.Context()
		for _, name := range []string{"One", "Two"} {
			base := name + "/Film"
			w.shareImport(base+".mp4", strings.Repeat("x", 1<<20)+name+strings.Repeat("x", 3<<20))
			w.shareImport(base+".info.json", fmt.Sprintf(`{"extractor":"youtube","id":%q,"channel":%q,"channel_id":%q}`, name, name, name))
			w.shareImport(base+".en.srt", "")
			w.shareImport(base+".fr.srt", name)
			if !together && name == "One" {
				if why := w.queue.RecordImport(ctx, w.scanImport()[0]); why != "" {
					t.Fatal(why)
				}
			}
		}
		rows := w.scanImport()
		record := w.queue.Importer(ctx, rows)
		for i, row := range rows {
			if i == 0 && !together {
				continue
			}
			if row.Problem != "" || len(row.Record.Files) != 4-i {
				t.Fatalf("preview %s: %s, %v", row.Path, row.Problem, row.Record.Files)
			}
			if i == 1 {
				w.must(os.Remove(filepath.Join(w.library.Path, "Two/Film.en.srt")))
			}
			if why := record(row); why != "" {
				t.Fatal(why)
			}
			item, err := w.store.FindItem(ctx, "youtube", row.Record.Media.ID)
			w.must(err)
			files, err := w.store.ListFiles(ctx, item.ID)
			w.must(err)
			if len(files) != 4-i {
				t.Fatal(files)
			}
			for _, f := range files {
				if i == 1 && strings.HasSuffix(f.Path, ".en.srt") {
					t.Fatal("recorded duplicate empty subtitles")
				}
			}
		}
	}
}

func TestImportShareClips(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	for i := range 300 {
		w.shareImport(fmt.Sprintf("Clip [%03d].mp4", i), fmt.Sprintf("video %03d", i))
	}
	start := time.Now()
	rows := w.scanImport()
	record := w.queue.Importer(ctx, rows)
	for _, r := range rows {
		if why := record(r); why != "" {
			t.Fatal(r.Path, r.Problem, why)
		}
	}
	n, err := w.store.CountItems(ctx, store.ItemQuery{States: []model.ItemState{model.ItemHave}})
	w.must(err)
	if n != 300 {
		t.Fatal(n)
	}
	t.Log("scan and record", time.Since(start))
}

func TestImportLinkedSidecar(t *testing.T) {
	w := newWorld(t)
	w.putImport("First [a].mp4", "one")
	w.putImport("Second [b].mp4", "second")
	w.must(os.Link(w.putImport("First [a].srt", ""), filepath.Join(w.library.Path, "Second [b].srt")))
	if why := w.scanImport()[1].Problem; !strings.Contains(why, "First") {
		t.Fatal("offered a hard link", why)
	}
}
