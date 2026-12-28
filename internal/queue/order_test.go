package queue

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const episodes = 6

// spacing says when episode n was published, as yt-dlp puts it. The first is the oldest.
var spacing = map[string]func(n int) map[string]any{
	"no dates":     func(int) map[string]any { return map[string]any{} },
	"one same day": func(int) map[string]any { return map[string]any{"upload_date": "20261201"} },
	"two a day":    func(n int) map[string]any { return map[string]any{"upload_date": fmt.Sprintf("202612%02d", (n+1)/2)} },
	"exact times": func(n int) map[string]any {
		return map[string]any{"timestamp": time.Date(2026, 12, 1, n, 0, 0, 0, time.UTC).Unix()}
	},
}

// From a listing to what a limit deletes: it never deletes a video while it keeps an older one, and deletes
// nothing if it cannot know.
func TestLimitGoesByAge(t *testing.T) {
	t.Parallel()
	type listing struct {
		name, host string
		channel    bool
	}
	youtube := listing{"YouTube channel", "www.youtube.com", true}
	for _, from := range []listing{youtube, {"channel", "example.test", true}, {"playlist", "example.test", false}} {
		for _, isRising := range []bool{false, true} {
			for dates := range spacing {
				for _, isDated := range []bool{false, true} { // whether the listing itself has the dates
					hasDates := dates != "no dates"
					if isDated && !hasDates {
						continue
					}
					// YouTube lists no channel that way. If it does one day, dates that differ show it.
					if from == youtube && isRising && (!hasDates || dates == "one same day") {
						continue
					}
					showsWay := isDated && dates != "one same day" || from == youtube && !isRising
					block := map[string]int{"no dates": episodes, "one same day": episodes, "two a day": 2, "exact times": 1}[dates]
					if showsWay {
						block = 1
					}
					t.Run(fmt.Sprintf("%s, rising %t, %s, dated %t", from.name, isRising, dates, isDated), func(t *testing.T) {
						t.Parallel()
						w := newWorld(t)
						w.noFeed()
						show, _ := w.addShow(w.episodeList(from.host, from.channel, isRising, spacing[dates], isDated), Pick{What: PickAll}, true)
						// Real downloads take most of the time, and a few show that they note the dates like this.
						if isRising && dates == "two a day" && !isDated {
							w.start()
							w.untilHave(show, allEpisodes()...)
							w.must(w.stop())
						} else {
							w.arrive(spacing[dates])
						}
						w.checkLimits(show, block)
					})
				}
			}
		}
	}
}

// episodeList makes a list of episodes, from the newest down or rising from the oldest.
func (w *world) episodeList(host string, isChannel, isRising bool, dates func(int) map[string]any, isDated bool) string {
	var entries []any
	for n := range episodes {
		if n++; !isRising {
			n = episodes + 1 - n
		}
		name := fmt.Sprintf("ep%d", n)
		page := map[string]any{"timestamp": nil, "channel": "Films", "channel_id": filmsID}
		for field, value := range dates(n) {
			page[field] = value
		}
		entry := map[string]any{"_type": "url", "ie_key": "Fake", "id": name, "url": w.fake.Video(host, name, page), "title": name}
		if isDated {
			for field, value := range dates(n) {
				entry[field] = value
			}
		}
		entries = append(entries, entry)
	}
	extra := map[string]any{"id": "PL1", "title": "Films"}
	if isChannel {
		extra = map[string]any{"id": filmsID, "channel_id": filmsID, "channel": "Films", "title": "Films"}
	}
	return w.fake.List(host, "list", entries, extra)
}

// allEpisodes names them from the oldest.
func allEpisodes() (names []string) {
	for n := range episodes {
		names = append(names, fmt.Sprintf("ep%d", n+1))
	}
	return names
}

// arrive notes every episode as downloaded, as its page would date it, with a file on the disk.
func (w *world) arrive(dates func(int) map[string]any) {
	w.t.Helper()
	ctx := w.t.Context()
	for range episodes {
		job, err := w.store.ClaimJob(ctx, time.Minute, "", store.Skip{})
		w.must(err)
		item, err := w.store.GetItem(ctx, job.ItemID)
		w.must(err)
		var n int
		_, err = fmt.Sscanf(item.Media.ID, "ep%d", &n)
		w.must(err)
		item.Media.PublishedAt = time.Time{}
		if day, isDay := dates(n)["upload_date"].(string); isDay {
			item.Media.PublishedAt, err = time.Parse("20060102", day)
			w.must(err)
		} else if at, isExact := dates(n)["timestamp"].(int64); isExact {
			item.Media.PublishedAt = time.Unix(at, 0)
		}
		w.must(w.store.UpdateItemMedia(ctx, item.ID, item.Media))
		path := filepath.Join(w.library.Path, item.Media.ID+".mkv")
		w.must(os.WriteFile(path, []byte(item.Media.ID), 0o644))
		info, err := os.Stat(path)
		w.must(err)
		w.must(w.store.CompleteJob(ctx, job, w.library.ID, []store.File{{LibraryID: w.library.ID, Path: filepath.Base(path),
			Kind: string(filing.FileMedia), Size: info.Size(), ModifiedAt: info.ModTime()}}))
	}
}

// checkLimits tries every limit on a show whose episodes' age is known only in blocks of so many.
func (w *world) checkLimits(show store.Show, block int) {
	w.t.Helper()
	all := allEpisodes()
	wanted := func(keep int) []string { return all[:(episodes-keep)/block*block] } // the oldest
	for keep := 1; keep <= episodes; keep++ {
		show = w.show(show.ID)
		show.Keep = store.Keep{Last: keep, Unwatched: true}
		comes, unclear, err := w.queue.Excess(w.t.Context(), show)
		w.must(err)
		names := []string{}
		for _, one := range comes {
			names = append(names, strings.TrimPrefix(one.Title, "Video "))
		}
		if block == 1 && !slices.IsSortedFunc(names, func(a, b string) int { return cmp.Compare(b, a) }) {
			w.t.Errorf("keep %d: told in the order %v", keep, names)
		}
		slices.Sort(names)
		if want := wanted(keep); !slices.Equal(names, want) {
			w.t.Errorf("keep %d: would delete %v, want %v", keep, names, want)
		}
		if isShort := len(names) < episodes-keep; isShort != (unclear > 0) {
			w.t.Errorf("keep %d: %d go and %d are unclear", keep, len(names), unclear)
		}
	}
	const keep = 3
	w.keep(show, store.Keep{Last: keep, Unwatched: true}, model.Skip{})
	w.queue.tidy(w.t.Context(), true)
	if got := w.ids(show, model.ItemDeleted); !slices.Equal(got, wanted(keep)) {
		w.t.Errorf("deleted %v, want %v", got, wanted(keep))
	}
	if left := w.tree(); slices.ContainsFunc(wanted(keep), func(name string) bool { return strings.Contains(strings.Join(left, " "), name) }) {
		w.t.Errorf("on disk: %q", left)
	}
}
