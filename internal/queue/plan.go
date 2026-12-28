// Deciding where something is filed, and adding it. The preview and the real thing share this code,
// so what a person saw is where the file goes.
package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// Refusal is a request the queue will not carry out, in a sentence for the person who made it.
type Refusal struct {
	Text string
	// Known is set when dlish already has the video or is already fetching it.
	Known bool
}

func (r *Refusal) Error() string { return r.Text }

// ---- Preview ----

// Preview returns where media would be filed in a library, without reserving anything. item is the
// video if dlish already knows it, else nil. profileID may be zero.
func (q *Queue) Preview(ctx context.Context, media model.Media, item *store.Item, library model.Library, profileID int64) (filing.Plan, error) {
	var listing *model.Listing
	if item != nil {
		var err error
		if listing, err = q.listingOf(ctx, *item); err != nil {
			return filing.Plan{}, err
		}
	}
	return q.preview(ctx, media, listing, item, library, profileID)
}

func (q *Queue) preview(ctx context.Context, media model.Media, listing *model.Listing, item *store.Item, library model.Library, profileID int64) (filing.Plan, error) {
	profile, err := q.profile(ctx, profileID, library)
	if err != nil {
		return filing.Plan{}, err
	}
	request := filing.Request{Library: library, Media: media, Playlist: listing, AddedAt: time.Now()}
	if item != nil {
		request.AddedAt, request.Season, request.Episode = item.CreatedAt, item.Season, item.Episode
	}
	if library.Layout == model.LayoutShow {
		key := request.SeriesKey()
		if request.Episode == 0 {
			date := cmp.Or(media.PublishedAt, request.AddedAt)
			if request.Season, request.Episode, err = q.Store.PreviewEpisode(ctx, key, usesSiteNumbers(listing), media, date); err != nil {
				return filing.Plan{}, err
			}
		}
		if request.ShowFolder, err = q.Store.PreviewShowFolder(ctx, library.ID, key, request.ShowFolders()); err != nil {
			return filing.Plan{}, err
		}
	}
	return filing.NewPlan(request, expectedFiles(media, profile))
}

// expectedFiles names what a download will leave. Video is always put into mkv.
func expectedFiles(media model.Media, profile model.Profile) []string {
	extension := "mkv"
	if profile.AudioOnly && !unfinished(media.LiveStatus) {
		extension = cmp.Or(media.AudioExt, "m4a")
	}
	return []string{"media.info.json", "media.jpg", "media." + extension}
}

// reserve gives an item its permanent episode number and its show's folder, once, and returns the
// request to file it with.
func (q *Queue) reserve(ctx context.Context, item store.Item, library model.Library) (filing.Request, error) {
	listing, err := q.listingOf(ctx, item)
	if err != nil {
		return filing.Request{}, err
	}
	request := filing.Request{Library: library, Media: item.Media, Playlist: listing, AddedAt: item.CreatedAt}
	if library.Layout != model.LayoutShow {
		return request, nil
	}
	key := request.SeriesKey()
	items, err := q.Store.AllocateEpisodes(ctx, key, usesSiteNumbers(listing), []int64{item.ID})
	if err != nil {
		return request, err
	}
	request.Season, request.Episode = items[0].Season, items[0].Episode
	request.ShowFolder, err = q.Store.ClaimShowFolder(ctx, library.ID, key, request.ShowFolders())
	return request, err
}

// usesSiteNumbers reports whether a show may take over its site's season and episode numbers. Channels
// never do: a few of their videos can belong to some series, and the rest would have no number.
func usesSiteNumbers(listing *model.Listing) bool {
	return listing != nil && listing.Source == model.SourcePlaylist
}

// ---- Adding ----

// Add queues a download. again confirms fetching a video that was deleted, ignored or went missing;
// one that is still in its library is refused all the same, because dlish never replaces a file. One
// that waits behind others, because it came with a show, moves to the front and keeps its place in the
// show. One that was about to be deleted stays, and is not fetched. A *Refusal explains why not.
func (q *Queue) Add(ctx context.Context, media model.Media, route store.Route, profileID int64, again bool) (store.Item, error) {
	return q.add(ctx, media, route, profileID, again, false)
}

// Record is an explicit request. Subscriptions still wait for a replay.
func (q *Queue) Record(ctx context.Context, media model.Media, route store.Route, profileID int64, again bool) (store.Item, error) {
	return q.add(ctx, media, route, profileID, again, true)
}

func (q *Queue) add(ctx context.Context, media model.Media, route store.Route, profileID int64, again, record bool) (store.Item, error) {
	if unfinished(media.LiveStatus) != record {
		return store.Item{}, &Refusal{Text: "Check the link again. Choose Record for a live stream or Download for a replay."}
	}
	if record && media.LiveStatus == model.LiveNow {
		if err := checkStart(media); err != nil {
			return store.Item{}, &Refusal{Text: err.Error()}
		}
	}
	library, err := q.Store.GetLibrary(ctx, route.LibraryID)
	if err != nil {
		return store.Item{}, err
	}
	if record {
		media.Recording = &model.Recording{Site: siteKey(media.Site)}
		if media.LiveStatus == model.LiveUpcoming {
			media.Recording.Scheduled = media.StartsAt
			if media.Recording.Scheduled.IsZero() {
				media.Recording.Scheduled = time.Now()
			}
		}
	}
	item, created, err := q.Store.AddItem(ctx, media, route)
	if err != nil {
		return item, err
	}
	if !created {
		if !record {
			if isMoved, err := q.moveUp(ctx, item.ID); err != nil {
				return item, err
			} else if isMoved {
				return q.Store.GetItem(ctx, item.ID)
			}
		}
		if item, err = q.wantAgain(ctx, item, media, route, again); err != nil || item.State == model.ItemHave {
			return item, err
		}
	}
	site := siteKey(media.Site)
	if record {
		site = store.RecordingSite
	} else if _, err := q.reserve(ctx, item, library); err != nil {
		return item, err
	}
	if _, _, err := q.Store.EnqueueJob(ctx, store.NewJob{ItemID: item.ID, Site: site, ProfileID: profileID}); err != nil {
		return item, err
	}
	q.Changes.Item(item.ID)
	q.Wake()
	return q.Store.GetItem(ctx, item.ID)
}

// moveUp puts an item's download before those of shows, and reports whether it waited behind them.
func (q *Queue) moveUp(ctx context.Context, itemID int64) (bool, error) {
	q.control.Lock()
	defer q.control.Unlock()
	err := q.Store.MoveUp(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	q.Changes.Item(itemID)
	q.Wake()
	return true, nil
}

// wantAgain decides whether a known video may be queued, and routes it afresh. It returns one that dlish has only if
// that was about to be deleted: then it stays.
func (q *Queue) wantAgain(ctx context.Context, item store.Item, media model.Media, route store.Route, again bool) (store.Item, error) {
	item, err := q.CheckStillThere(ctx, item)
	if err != nil {
		return item, err
	}
	if item.State == model.ItemHave {
		if isKept, err := q.Store.KeepItem(ctx, item.ID); err != nil {
			return item, err
		} else if isKept {
			q.Changes.Item(item.ID)
			q.Changes.Status()
			return item, nil
		}
		if item, err = q.Store.GetItem(ctx, item.ID); err != nil { // its turn may just have come
			return item, err
		}
	}
	if item.State == model.ItemHave || item.State != model.ItemWanted && !again {
		return item, &Refusal{Known: true, Text: map[model.ItemState]string{
			model.ItemHave:    "dlish already has this.",
			model.ItemMissing: "dlish had this, but the file is gone from its library. You can download it again.",
			model.ItemDeleted: "This was deleted from the archive. You can download it again.",
			model.ItemIgnored: "This was skipped on purpose. You can still download it.",
		}[item.State]}
	}
	if err := q.Store.WantItem(ctx, item.ID, route); errors.Is(err, store.ErrJobOpen) {
		return item, &Refusal{Known: true, Text: "This is already in the queue."}
	} else if err != nil {
		return item, err
	}
	q.Changes.Setup()  // it may have been a tombstone
	q.Changes.Status() // or about to become one
	if err := q.Store.UpdateItemMedia(ctx, item.ID, media); err != nil {
		return item, err
	}
	return q.Store.GetItem(ctx, item.ID)
}

// CheckStillThere looks for the video of an item dlish has, and marks it missing if it is gone. If
// the library is not mounted it changes nothing.
func (q *Queue) CheckStillThere(ctx context.Context, item store.Item) (store.Item, error) {
	// A request can arrive in the middle of deletion, while shelves is
	// already locked. During a move the old path can also be missing
	// temporarily. Leave the record alone until the shelves are stable.
	if item.State != model.ItemHave {
		return item, nil
	}
	if !q.shelves.TryRLock() {
		q.recheckLater(ctx, item.ID)
		return item, nil
	}
	defer q.shelves.RUnlock()
	return q.checkFile(ctx, item)
}

// Coalesce requests without waiting recursively on the deletion lock.
func (q *Queue) recheckLater(ctx context.Context, id int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.rechecking == nil {
		q.rechecking = map[int64]bool{}
	}
	if q.rechecking[id] {
		return
	}
	q.rechecking[id] = true
	go func() {
		defer func() { q.mu.Lock(); delete(q.rechecking, id); q.mu.Unlock() }()
		q.shelves.RLock()
		defer q.shelves.RUnlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		item, err := q.Store.GetItem(ctx, id)
		if err != nil || item.State != model.ItemHave {
			return
		}
		if now, err := q.checkFile(ctx, item); err == nil && now.State == model.ItemMissing {
			q.Changes.Item(id)
		}
	}()
}

func (q *Queue) checkFile(ctx context.Context, item store.Item) (store.Item, error) {
	if pending, err := q.Store.PendingRename(ctx, item.ID); err != nil || pending {
		return item, err
	}
	files, err := q.Store.ListFiles(ctx, item.ID)
	if err != nil {
		return item, err
	}
	for _, file := range files {
		if file.Kind != string(filing.FileMedia) {
			continue
		}
		library, err := q.Store.GetLibrary(ctx, file.LibraryID)
		if err != nil {
			return item, err
		}
		_, statErr := os.Lstat(filepath.Join(library.Path, filepath.FromSlash(file.Path)))
		if !errors.Is(statErr, os.ErrNotExist) || filing.CheckMounted(library.Path) != nil {
			return item, nil
		}
		if pending, err := q.Store.PendingRename(ctx, item.ID); err != nil || pending {
			return item, err
		}
		if err := q.Store.MarkMissing(ctx, item.ID); err != nil {
			return item, err
		}
		item.State = model.ItemMissing
	}
	return item, nil
}

// sharedSuffixes are second labels that countries sell names under, as in example.co.uk.
var sharedSuffixes = []string{"ac", "co", "com", "edu", "go", "gov", "ne", "net", "or", "org"}

// siteKey is what "one download per site" counts. Sections such as music.example.com and pages such
// as artist.example.com share one server's patience, so it is the host's last two labels, or three
// under a shared suffix. Guessing wrong only changes who waits for whom.
func siteKey(host string) string {
	labels := strings.Split(strings.ToLower(host), ".")
	last := len(labels) - 1
	if last < 2 || strings.Contains(host, ":") || labels[last] != "" && unicode.IsDigit(rune(labels[last][0])) {
		return cmp.Or(strings.ToLower(host), "unknown")
	}
	keep := 2
	if len(labels[last]) == 2 && slices.Contains(sharedSuffixes, labels[last-1]) {
		keep = 3
	}
	return strings.Join(labels[len(labels)-keep:], ".")
}

// Sentence makes an error readable on its own, for a person.
func Sentence(err error) string {
	text := strings.TrimSpace(err.Error())
	first, size := utf8.DecodeRuneInString(text)
	return fmt.Sprintf("%c%s.", unicode.ToUpper(first), strings.TrimSuffix(text[size:], "."))
}
