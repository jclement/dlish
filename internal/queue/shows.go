// Whole channels and playlists: choosing videos from a listing, and adding them together.
//
// Adding never waits for hundreds of lookups. Each video is stored with the little its listing says,
// and its own page is read when its turn to download comes. See readDetails.
package queue

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jclement/dlish/internal/feed"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// roughBy is how much a rough date may be too early, from rounding to whole days.
const roughBy = 48 * time.Hour

// ---- Choosing ----

// What says which of a listing's videos are wanted.
type What string

const (
	PickAll    What = "all"
	PickNewest What = "newest"
	PickSince  What = "since"
	PickChosen What = "chosen"
	PickNone   What = "none" // new videos only, for a subscription
)

// Pick is a choice of videos from a listing.
type Pick struct {
	What   What
	Newest int       // for PickNewest
	Since  time.Time // for PickSince
	Chosen []int     // for PickChosen: positions in the listing, from 0
	// Again also takes chosen videos that were deleted, skipped or cancelled before. Without it they stay out.
	Again bool
}

// Check returns a *Refusal if the choice makes no sense for a listing of count videos.
func (p Pick) Check(count int, subscribe bool) error {
	switch p.What {
	case PickAll:
		return nil
	case PickNone:
		if subscribe {
			return nil
		}
		return &Refusal{Text: "Choose which videos to download."}
	case PickNewest:
		if p.Newest > 0 {
			return nil
		}
		return &Refusal{Text: "Choose how many videos to download, from 1."}
	case PickSince:
		if !p.Since.IsZero() {
			return nil
		}
		return &Refusal{Text: "Choose the date to start from."}
	case PickChosen:
		if subscribe {
			return &Refusal{Text: "Picking videos one by one only works for a single download, not for a subscription."}
		}
		for _, at := range p.Chosen {
			if at < 0 || at >= count {
				return &Refusal{Text: "The list has changed since you looked. Look the link up again."}
			}
		}
		if len(p.Chosen) > 0 {
			return nil
		}
		return &Refusal{Text: "Tick at least one video."}
	}
	return &Refusal{Text: "Choose which videos to download."}
}

// apply marks what is wanted and returns every entry in the order to download: newest first for a
// channel, and the list's own order for a playlist. The newest are counted without what skip leaves out.
func (p Pick) apply(listing model.Listing, skip model.Skip) []store.Entry {
	entries := make([]store.Entry, len(listing.Entries))
	for i, entry := range listing.Entries {
		entries[i] = store.Entry{ListingEntry: entry, JobSite: jobSite(entry, listing), Again: p.Again}
	}
	want := func(at int) bool {
		entries[at].LeftOut = leftOutBy(skip, listing.Entries[at])
		entries[at].Wanted = entries[at].LeftOut == ""
		return entries[at].Wanted
	}
	newest := byDate(listing.Entries)
	switch p.What {
	case PickAll:
		for i := range entries {
			want(i)
		}
	case PickNewest:
		left := p.Newest
		for _, at := range newest {
			if left > 0 && want(at) {
				left--
			}
		}
	case PickSince:
		for i, entry := range listing.Entries {
			entries[i].NotBefore = p.Since
			if !isBefore(entry, p.Since) {
				want(i)
			}
		}
	case PickChosen:
		for _, at := range p.Chosen {
			entries[at].Wanted = true
		}
	}
	if listing.Source != model.SourceChannel {
		return entries
	}
	ordered := make([]store.Entry, len(entries))
	for i, at := range newest {
		ordered[i] = entries[at]
	}
	return ordered
}

// byDate returns positions from newest to oldest. Entries without a date keep their order after the
// others: a listing that dates none is taken as it comes, which for channels is newest first.
func byDate(entries []model.ListingEntry) []int {
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return entries[b].PublishedAt.Compare(entries[a].PublishedAt) })
	return order
}

// newestFirst returns the keys of a listing from the newest video to the oldest, going by the order it has
// them in, or nothing if that says nothing about their age. Dates or numbers show which way it runs, but only
// if every entry has one: a few can run one way by chance, and the place of the others would be a guess.
// Without that, only a YouTube channel is known to begin with its newest video, unless a date in it says
// otherwise. Nothing tells how the parts of a listing made of several fit together.
func newestFirst(listing model.Listing) []string {
	entries := listing.Entries
	keys := make([]string, len(entries))
	for i, entry := range entries {
		if entry.Tab != entries[0].Tab {
			return nil
		}
		keys[i] = entry.Key()
	}
	byDate := directionOf(entries, func(e model.ListingEntry) bool { return !e.PublishedAt.IsZero() }, compareDates)
	byNumber := directionOf(entries, func(e model.ListingEntry) bool { return e.Episode > 0 && !e.IsSpecial }, compareNumbers)
	rises, falls := byDate.rises || byNumber.rises, byDate.falls || byNumber.falls
	switch isShown := byDate.isShown() || byNumber.isShown(); {
	case rises && falls, !isShown && (rises || !isYouTubeChannel(listing)):
		return nil
	case rises:
		slices.Reverse(keys)
	}
	return keys
}

// direction says whether entries become newer anywhere on the way down a listing, and whether they become
// older. isWhole is set if every entry had its say.
type direction struct{ rises, falls, isWhole bool }

func (d direction) isShown() bool { return d.isWhole && d.rises != d.falls }

// directionOf compares each entry that has what counts with the one before it, however far up that is.
func directionOf(entries []model.ListingEntry, has func(model.ListingEntry) bool, compare func(a, b model.ListingEntry) int) direction {
	found := direction{isWhole: true}
	var last *model.ListingEntry
	for i, entry := range entries {
		if !has(entry) {
			found.isWhole = false
			continue
		}
		if last != nil {
			order := compare(entry, *last)
			found.rises, found.falls = found.rises || order > 0, found.falls || order < 0
		}
		last = &entries[i]
	}
	return found
}

func compareNumbers(a, b model.ListingEntry) int {
	return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Episode, b.Episode))
}

// compareDates is 0 for rough dates less than a day apart, which can come from the time of asking.
func compareDates(a, b model.ListingEntry) int {
	if (a.IsRough || b.IsRough) && a.PublishedAt.Sub(b.PublishedAt).Abs() < 24*time.Hour {
		return 0
	}
	return a.PublishedAt.Compare(b.PublishedAt)
}

// leftOutBy says why a subscription does not want a listed video, or nothing if it may.
func leftOutBy(skip model.Skip, entry model.ListingEntry) store.LeftOut {
	if !skip.Entry(entry) {
		return ""
	}
	entry.IsMembersOnly = false
	if skip.Entry(entry) {
		return store.LeftOutSkipped
	}
	return store.LeftOutMembers
}

// isBefore reports whether an entry is certainly older than a time. One without a date is not.
func isBefore(entry model.ListingEntry, limit time.Time) bool {
	published := entry.PublishedAt
	if published.IsZero() {
		return false
	}
	if entry.IsRough {
		published = published.Add(roughBy)
	}
	return published.Before(limit)
}

func jobSite(entry model.ListingEntry, listing model.Listing) string {
	if link, err := ytdlp.ParseURL(entry.URL); err == nil {
		return siteKey(link.Hostname())
	}
	return siteKey(listing.Site)
}

// Count is what a choice comes to.
type Count struct {
	New, Have, Queued, Removed int
	Skipped                    int // left out by the subscription
	// IsLimit means New may turn out lower, because some videos show their date or length only on their
	// own page.
	IsLimit bool
}

// CountPick says what adding a listing with a choice would do now.
func (q *Queue) CountPick(ctx context.Context, listing model.Listing, pick Pick, skip model.Skip) (Count, error) {
	var count Count
	known, err := q.Store.KnownEntries(ctx, listing.Entries)
	if err != nil {
		return count, err
	}
	hasLength := skip.ShorterThan > 0 || skip.LongerThan > 0
	count.Skipped = countWanted(pick.apply(listing, model.Skip{}))
	for _, entry := range pick.apply(listing, skip) {
		if !entry.Wanted {
			continue
		}
		count.Skipped--
		switch found, isKnown := known[entry.Key()]; {
		case !isKnown:
			count.New++
			count.IsLimit = count.IsLimit || pick.What == PickSince && (entry.PublishedAt.IsZero() || entry.IsRough) ||
				hasLength && entry.Duration == 0
		case found.State == model.ItemHave:
			count.Have++
		case found.Open:
			count.Queued++
		case pick.Again:
			count.New++
		default:
			count.Removed++
		}
	}
	return count, nil
}

func countWanted(entries []store.Entry) int {
	count := 0
	for _, entry := range entries {
		if entry.Wanted {
			count++
		}
	}
	return count
}

// ---- Adding ----

// NewShow is a listing someone wants.
type NewShow struct {
	Listing   model.Listing
	Pick      Pick
	Route     store.Route
	ProfileID int64 // zero means the library's
	Subscribe bool
	Skip      model.Skip // only for a subscription
}

// AddShow queues the chosen videos of a listing and, if asked to, subscribes to it. A *Refusal
// explains why not.
func (q *Queue) AddShow(ctx context.Context, wanted NewShow) (store.Show, store.Tally, error) {
	if len(wanted.Listing.Entries) == 0 && !wanted.Subscribe {
		return store.Show{}, store.Tally{}, &Refusal{Text: "This list is empty."}
	}
	if err := wanted.Pick.Check(len(wanted.Listing.Entries), wanted.Subscribe); err != nil {
		return store.Show{}, store.Tally{}, err
	}
	if !wanted.Subscribe {
		wanted.Skip = model.Skip{}
	}
	request := store.NewShow{Listing: wanted.Listing, Entries: wanted.Pick.apply(wanted.Listing, wanted.Skip),
		Order: newestFirst(wanted.Listing), Skip: wanted.Skip, Route: wanted.Route,
		ProfileID: wanted.ProfileID, Subscribe: wanted.Subscribe, Since: wanted.Pick.checksSince(wanted.Listing, time.Now()),
		// An empty answer can be a passing fault. What the site lists after it is not new.
		Unlisted: len(wanted.Listing.Entries) == 0 && (wanted.Pick.What == PickNone || wanted.Pick.What == PickNewest)}
	if wanted.Subscribe {
		request.NextCheck = q.nextCheck(wanted.Listing, time.Now())
	}
	show, tally, err := q.Store.AddShow(ctx, request)
	if err != nil {
		return show, tally, err
	}
	q.announce(tally)
	q.Changes.Setup()
	return show, tally, nil
}

// checksSince is the date before which later checks of a subscription leave videos out. A listing that
// was cut short when someone subscribed would otherwise make every old video look new on the next day.
// In a playlist an old video can really be new, so there only a date someone chose counts.
func (p Pick) checksSince(listing model.Listing, now time.Time) time.Time {
	switch {
	case p.What == PickSince:
		return p.Since
	case p.What == PickAll || listing.Source != model.SourceChannel:
		return time.Time{}
	}
	return now.Add(-roughBy).UTC()
}

// announce tells the interface and the workers about videos that were added together.
func (q *Queue) announce(tally store.Tally) {
	for _, id := range tally.Added {
		q.Changes.Item(id)
	}
	q.Changes.Shows()
	q.Changes.Status() // some may have been about to be deleted
	q.Wake()
}

// Example returns where a video of a listing would be filed, to show before adding. Its date may be a
// guess, and so its number, because only the video's own page has the real one.
func (q *Queue) Example(ctx context.Context, listing model.Listing, library model.Library, profileID int64) (filing.Plan, error) {
	media := model.Media{Extractor: listing.Extractor, ID: "id", Title: "Title", Site: listing.Site,
		Channel: listing.Channel, ChannelID: listing.ChannelID, PublishedAt: time.Now().UTC()}
	if len(listing.Entries) > 0 {
		first := listing.Entries[0]
		if listing.Source == model.SourceChannel {
			first = listing.Entries[byDate(listing.Entries)[0]]
		}
		media.Extractor, media.ID, media.Title = first.Extractor, first.ID, first.Title
		media.PublishedAt = cmp.Or(first.PublishedAt, media.PublishedAt)
		media.Season, media.Episode, media.IsSpecial = first.Season, first.Episode, first.IsSpecial
	}
	listing.Entries = nil
	return q.preview(ctx, media, &listing, nil, library, profileID)
}

// ---- Reading a video's own page ----

// errLeftOut ends a run whose video is not downloaded after all, with its job gone from the store.
var errLeftOut = errors.New("this video was left out")

// readDetails completes what a listing said about a video, and asks again about a stream that had not
// finished, because downloading one that is running would record it from the middle, for ever. It
// returns errLeftOut, with the job gone, if this video is not wanted after all.
func (q *Queue) readDetails(r *run, runner ytdlp.Runner) error {
	media := r.item.Media
	if r.item.Detailed && !unfinished(media.LiveStatus) && r.job.ErrorClass != model.ErrNotLiveYet {
		return q.leaveUnwanted(r)
	}
	probe, err := q.probeWith(r.ctx, runner, media.URL)
	if err != nil {
		return err
	}
	if probe.Media == nil && !r.item.Detailed {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "This is a list inside the list, not a video. Add it with its own link."}
	}
	if probe.Media == nil || r.item.Detailed && probe.Media.ID != media.ID {
		return &ytdlp.Error{Class: model.ErrUnavailable, Message: "This link no longer leads to the video."}
	}
	fresh := *probe.Media
	if r.item.Detailed {
		fresh.Extractor = media.Extractor // the item's identity cannot change any more
	} else {
		keepListed(&fresh, media)
	}
	err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, fresh)
	if errors.Is(err, store.ErrDuplicate) {
		known, err := q.Store.FindItem(r.ctx, fresh.Extractor, fresh.ID)
		if err != nil {
			return err
		}
		if err := q.Store.MergeItem(r.ctx, r.job, known.ID); err != nil {
			return err
		}
		q.Changes.Status() // that one may have been about to be deleted
		return errLeftOut
	}
	if err != nil {
		return err
	}
	r.item.Media, r.item.Detailed = fresh, true
	if err := q.leaveUnwanted(r); err != nil {
		return err
	}
	if unfinished(fresh.LiveStatus) {
		return &ytdlp.Error{Class: model.ErrNotLiveYet,
			Message: "This stream has not ended yet. dlish downloads the replay when it has."}
	}
	return nil
}

// keepListed fills in what only the listing said.
func keepListed(fresh *model.Media, listed model.Media) {
	if fresh.Season == 0 && !fresh.IsSpecial {
		fresh.Season, fresh.IsSpecial = listed.Season, listed.IsSpecial
	}
	fresh.Episode = cmp.Or(fresh.Episode, listed.Episode)
	fresh.IsShort = fresh.IsShort || listed.IsShort
	fresh.IsMembersOnly = fresh.IsMembersOnly || listed.IsMembersOnly
}

func unfinished(status model.LiveStatus) bool {
	return status == model.LiveUpcoming || status == model.LiveNow
}

// listingOf returns the listing that files an item, or nil for a single link.
func (q *Queue) listingOf(ctx context.Context, item store.Item) (*model.Listing, error) {
	if item.ShowID == 0 {
		return nil, nil
	}
	show, err := q.Store.GetShow(ctx, item.ShowID)
	if err != nil {
		return nil, err
	}
	return &show.Listing, nil
}

// hasFeed reports whether a listing is a whole YouTube channel, for which there is a quick feed. The
// feed mixes everything the channel publishes, so it cannot stand for one tab, such as only streams.
func hasFeed(listing model.Listing) bool {
	return isYouTubeChannel(listing) && channelTab(listing.URL) == ""
}

func isYouTubeChannel(listing model.Listing) bool {
	return listing.Source == model.SourceChannel && siteKey(listing.Site) == "youtube.com" && feed.IsChannel(listing.ID)
}
