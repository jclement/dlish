// Looking for new videos in subscriptions.
//
// A check only ever adds. A site that answers with less than before had a problem or lost a video, and
// neither says that someone's files should go or that old videos are new.
package queue

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"path"
	"slices"
	"time"

	"github.com/jclement/dlish/internal/feed"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	feedEvery    = time.Hour
	listingEvery = 6 * time.Hour // where there is no feed, or it fails
	// safetyEvery is how often a channel's listing is read although its feed works, because nobody
	// promises that the feed is complete.
	safetyEvery = 24 * time.Hour
	// newestListed is how much of each tab of a channel that listing reads.
	newestListed = 50
	checkAgain   = time.Hour // after a failure
	longestWait  = listingEvery + listingEvery/10
	checkLimit   = 5 * time.Minute
)

// checkShows checks subscriptions one after another until ctx ends. What is due is in the database, so
// a check that a restart interrupts is simply still due.
func (q *Queue) checkShows(ctx context.Context) {
	for {
		q.checkDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-q.wakeChecks:
		case <-time.After(q.schedule.poll):
		}
	}
}

func (q *Queue) checkDue(ctx context.Context) {
	due, err := q.Store.DueShows(ctx, longestWait)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("looking for subscriptions to check", "error", err)
		}
		return
	}
	for _, show := range due {
		if ctx.Err() != nil {
			return
		}
		if !q.mayCheck(ctx, show) {
			continue // still due, and looked at again soon
		}
		q.setChecking(show.ID, true)
		q.checkShow(ctx, show)
		q.setChecking(show.ID, false)
		select {
		case <-ctx.Done():
		case <-time.After(q.Gap()):
		}
	}
}

// mayCheck holds a check back while its site wants calm or its library is not there, since what it
// found could not be downloaded.
func (q *Queue) mayCheck(ctx context.Context, show store.Show) bool {
	pauses, err := q.Store.SitePauses(ctx)
	if err != nil {
		return false
	}
	_, isPaused := pauses[siteKey(show.Listing.Site)]
	health, isKnown := q.Health()[show.LibraryID]
	return !isPaused && isKnown && health.Problem == ""
}

// checkShow looks once, and records the result.
func (q *Queue) checkShow(ctx context.Context, show store.Show) {
	limited, cancel := context.WithTimeout(ctx, checkLimit)
	defer cancel()
	result, err := q.look(limited, show)
	if ctx.Err() != nil {
		return // dlish is stopping, which says nothing about the site
	}
	if err != nil {
		failure := explain(err)
		switch failure.class {
		case model.ErrNeedsLogin, model.ErrMembersOnly, model.ErrBlocked, model.ErrUnsupported, model.ErrUnavailable, model.ErrDiskFull:
			result.NeedsUser = true
		}
		result.Problem, result.Next = failure.text, time.Now().Add(jitter(checkAgain))
		if errors.Is(err, context.DeadlineExceeded) {
			result.Problem = "The site took too long to answer."
		}
		if failure.class == model.ErrRateLimited {
			if err := q.Store.PauseSite(ctx, siteKey(show.Listing.Site), time.Now().Add(q.schedule.sitePause)); err != nil {
				slog.Error("pausing a site", "error", err)
			}
		}
		slog.Warn("a subscription could not be checked", "show", show.ID, "class", failure.class, "reason", failure.text)
	}
	tally, err := q.Store.RecordCheck(ctx, show.ID, result, subscriptionRoute)
	if err != nil {
		slog.Error("recording a check", "error", err)
		return
	}
	q.announce(tally)
}

func subscriptionRoute(show store.Show) store.Route {
	return store.Route{LibraryID: show.LibraryID, Reason: "It comes from your subscription to " + show.Listing.Title + "."}
}

// look finds entries the show has not listed before, by feed if there is one and that is enough. What a
// feed found counts even if the listing then fails.
func (q *Queue) look(ctx context.Context, show store.Show) (store.Check, error) {
	now := time.Now()
	result := store.Check{Next: q.nextCheck(show.Listing, now)}
	seen, err := q.Store.SeenEntries(ctx, show.ID)
	if err != nil {
		return result, err
	}
	if hasFeed(show.Listing) && !show.Unlisted {
		isEnough := false
		if result.Entries, isEnough, err = q.lookAtFeed(ctx, show, seen, now); err != nil || isEnough {
			return result, err
		}
	}
	only := 0
	if isYouTubeChannel(show.Listing) {
		only = newestListed // its lists start with the newest
	}
	listing, err := q.list(ctx, show.Listing, only)
	if err != nil {
		return result, err
	}
	if only > 0 && hasGap(listing.Entries, seen) {
		if listing, err = q.list(ctx, show.Listing, 0); err != nil {
			return result, err
		}
	}
	result.Entries, result.Order, result.Listed = unseen(listing.Entries, show, seen), newestFirst(listing), true
	result.Poster, result.Fanart = listing.Poster, listing.Fanart
	return result, nil
}

// lookAtFeed returns what a channel's feed has that is new, and whether the listing can wait.
func (q *Queue) lookAtFeed(ctx context.Context, show store.Show, seen map[string]bool, now time.Time) (fresh []store.Entry, isEnough bool, err error) {
	found, err := q.readFeed(ctx, show.Listing.ID)
	if errors.Is(err, feed.ErrLimited) {
		return nil, false, &ytdlp.Error{Class: model.ErrRateLimited, Raw: err.Error(),
			Message: "The site is limiting how much dlish may ask. Waiting helps."}
	}
	every := safetyEvery
	if err != nil {
		slog.Warn("the feed of a channel does not work, so its listing is read less often instead", "show", show.ID, "error", err)
		every = listingEvery
	}
	fresh = unseen(found, show, seen)
	mayHoldMore := len(found) >= feed.Size && len(fresh) == len(found)
	age := now.Sub(show.ListedAt)
	return fresh, !mayHoldMore && age >= 0 && age < every, nil // a time still to come was set by a wrong clock
}

// hasGap reports whether some tab may have more new videos than the part that was listed, as after
// months without a check. The lists start with the newest, so a tab whose oldest listed video is
// familiar has none. That it lists familiar ones at all is not enough: a feed may have found those.
func hasGap(listed []model.ListingEntry, seen map[string]bool) bool {
	isLastNew := map[int]bool{}
	for _, entry := range listed {
		isLastNew[entry.Tab] = !seen[entry.Key()]
	}
	for _, isNew := range isLastNew {
		if isNew {
			return true
		}
	}
	return false
}

// list reads a show's listing again: all of it, or only the first entries of each of its lists.
func (q *Queue) list(ctx context.Context, known model.Listing, only int) (model.Listing, error) {
	bin, release := q.Versions.Use()
	defer release()
	runner := q.Runner
	runner.Bin, runner.ListOnly = bin.Path, only
	probe, err := q.probeWith(ctx, runner, lastingURL(known))
	switch {
	case err != nil:
		return model.Listing{}, err
	case probe.Listing == nil || probe.Listing.SourceID() != known.SourceID():
		return model.Listing{}, &ytdlp.Error{Class: model.ErrUnavailable,
			Message: "The link no longer leads to this " + string(known.Source) + ". Nothing was changed."}
	case len(probe.Listing.Entries) == 0:
		return model.Listing{}, &ytdlp.Error{Class: model.ErrUnavailable,
			Message: "The site listed no videos at all, which is usually a passing problem. Nothing was changed."}
	}
	return *probe.Listing, nil
}

// unseen returns new entries in the order to download. Those too old for the subscription, or of a kind
// it skips, are noted, so that they do not count as new again.
func unseen(listed []model.ListingEntry, show store.Show, seen map[string]bool) []store.Entry {
	var fresh []store.Entry
	for _, entry := range listed {
		if !seen[entry.Key()] {
			one := store.Entry{ListingEntry: entry, JobSite: jobSite(entry, show.Listing), NotBefore: show.Since}
			if !show.Unlisted && !isBefore(entry, show.Since) {
				one.LeftOut = leftOutBy(show.Skip, entry)
				one.Wanted = one.LeftOut == ""
			}
			fresh = append(fresh, one)
		}
	}
	return fresh
}

// nextCheck spreads checks out, so that many subscriptions do not all ask at once.
func (q *Queue) nextCheck(listing model.Listing, now time.Time) time.Time {
	return now.Add(jitter(CheckEvery(listing)))
}

// CheckEvery is how often a subscription to a listing is checked.
func CheckEvery(listing model.Listing) time.Duration {
	if hasFeed(listing) {
		return feedEvery
	}
	return listingEvery
}

// jitter changes a wait by up to a tenth.
func jitter(wait time.Duration) time.Duration { return wait - wait/10 + rand.N(wait/5) }

// ---- Addresses ----

var channelTabs = []string{"videos", "streams", "shorts", "releases", "podcasts", "playlists"}

// channelTab returns the tab a YouTube channel's address names, or "".
func channelTab(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	if last := path.Base(parsed.Path); slices.Contains(channelTabs, last) {
		return last
	}
	return ""
}

// lastingURL returns an address that survives a YouTube channel changing its handle.
func lastingURL(listing model.Listing) string {
	if !isYouTubeChannel(listing) {
		return listing.URL
	}
	link := "https://www.youtube.com/channel/" + listing.ID
	if tab := channelTab(listing.URL); tab != "" {
		link += "/" + tab
	}
	return link
}

// ---- What a person can do ----

// CheckNow makes a subscription look for new videos at once.
func (q *Queue) CheckNow(ctx context.Context, id int64) error {
	show, err := q.Store.GetShow(ctx, id)
	if err != nil {
		return err
	}
	pauses, err := q.Store.SitePauses(ctx)
	if err != nil {
		return err
	}
	switch _, isPaused := pauses[siteKey(show.Listing.Site)]; {
	case show.Paused:
		return &Refusal{Known: true, Text: "This subscription is paused. Resume it, and dlish checks it straight away."}
	case isPaused:
		return &Refusal{Known: true, Text: "The site asked dlish to slow down. This is checked by itself once that is over."}
	case q.Health()[show.LibraryID].Problem != "":
		return &Refusal{Known: true, Text: q.Health()[show.LibraryID].Problem}
	}
	if err := q.Store.HurryCheck(ctx, id); err != nil {
		return err
	}
	q.WakeChecks()
	return nil
}

// WakeChecks makes the checker look at once for subscriptions that are due.
func (q *Queue) WakeChecks() {
	select {
	case q.wakeChecks <- struct{}{}:
	default:
	}
}

// IsChecking reports whether a subscription is being checked now.
func (q *Queue) IsChecking(id int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.checking == id
}

func (q *Queue) setChecking(id int64, isChecking bool) {
	q.mu.Lock()
	q.checking = 0
	if isChecking {
		q.checking = id
	}
	q.mu.Unlock()
	q.Changes.Shows()
}
