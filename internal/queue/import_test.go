package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func (w *world) putImport(name, data string) string {
	file := filepath.Join(w.library.Path, name)
	w.must(os.MkdirAll(filepath.Dir(file), 0755))
	w.must(os.WriteFile(file, []byte(data), 0600))
	return file
}

func (w *world) scanImport() []ImportRow {
	rows, err := w.queue.ScanImport(w.t.Context(), w.library, "", "youtube", func(int) {})
	w.must(err)
	return rows
}

func TestImportOwnership(t *testing.T) {
	for _, manage := range []bool{false, true} {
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
		if why := w.queue.RecordImport(ctx, rows[0], manage); why != "" {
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
			if f.Found == manage {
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
		if len(plan.Videos) != 1 || (plan.Videos[0].Why == "") != manage {
			t.Fatal(plan)
		}
		_, err = w.queue.Delete(ctx, item.ID)
		if (err == nil) != manage {
			t.Fatal(manage, err)
		}
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(w.library.Path, f.Path)); os.IsNotExist(err) != manage {
				t.Fatal(f, err)
			}
		}
		if !manage {
			data, err := os.ReadFile(main)
			w.must(err)
			if string(data) != "movie" {
				t.Fatal("changed video")
			}
		}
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
		if why := w.queue.RecordImport(ctx, rows[i], false); why != "" {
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
	if row.Record.Previous != item.ID {
		t.Fatal(row)
	}
	if why := w.queue.RecordImport(ctx, row, false); why != "" {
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
		if w.queue.RecordImport(ctx, rows[i], true) == "" {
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
	w.putImport("B [two].mp4", "two")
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
	why := w.queue.RecordImport(t.Context(), rows[0], false)
	cancel()
	close(release)
	if why != "" || <-done == nil {
		t.Fatal("second scan failed or first scan kept going", why)
	}
	if why = w.queue.RecordImport(ctx, rows[1], false); why == "" {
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
	if why := w.queue.RecordImport(t.Context(), rows[0], true); why == "" {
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
	}
	rows := w.scanImport()
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	var showID int64
	for _, row := range rows {
		if why := w.queue.RecordImport(ctx, row, true); why != "" {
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
