// Whole channels and playlists: what a listing holds, adding it, and subscriptions.
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
)

const (
	latestInList = 2
	latestShown  = 20

	mostWords    = 50 // to skip
	longestWord  = 100
	mostKept     = 100_000
	mostKeptDays = 36_500
)

// longest is the most seconds that fit a time.Duration.
const longest = int64(1<<63-1) / int64(time.Second)

// ---- A listing ----

// describeListing completes a lookup's answer for a channel or playlist.
func (s *Server) describeListing(ctx context.Context, answer Lookup, listing model.Listing, thumbnail string, library model.Library) (Lookup, error) {
	shown := &Listing{URL: listing.URL, Site: listing.Site, Title: listing.Title, Channel: listing.Channel,
		Source: listing.Source, Count: len(listing.Entries)}
	if listing.Thumbnail != "" {
		shown.Thumbnail = thumbnail
	}
	var err error
	if shown.Entries, err = s.showEntries(ctx, listing, 0); err != nil {
		return answer, err
	}
	show, err := s.Store.FindShow(ctx, listing)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return answer, err
	}
	if show.Subscribed {
		shown.SubscriptionID = show.ID
	}
	answer.Listing = shown
	plan, err := s.Queue.Example(ctx, listing, library, 0)
	if err != nil {
		return answer, err
	}
	answer.Destination = showDestination(library, plan.MediaPath())
	return answer, nil
}

// showEntries returns one page of a listing, with what dlish knows of each video.
func (s *Server) showEntries(ctx context.Context, listing model.Listing, from int) ([]ListingEntry, error) {
	entries := listing.Entries[min(from, len(listing.Entries)):min(from+entriesShown, len(listing.Entries))]
	known, err := s.Store.KnownEntries(ctx, entries)
	if err != nil {
		return nil, err
	}
	shown := make([]ListingEntry, len(entries))
	for i, entry := range entries {
		shown[i] = ListingEntry{Index: from + i, Title: cmp.Or(entry.Title, entry.URL), URL: entry.URL,
			DurationSeconds: int64(entry.Duration.Seconds())}
		switch found, isKnown := known[entry.Key()]; {
		case !isKnown:
		case found.State == model.ItemHave:
			shown[i].Known = "have"
		case found.Open:
			shown[i].Known = "queued"
		default:
			shown[i].Known = "removed"
		}
	}
	return shown, nil
}

func (s *Server) getEntries(_ http.ResponseWriter, r *http.Request) (any, error) {
	found, err := s.recall(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	number, err := readPage(r)
	if err != nil {
		return nil, err
	}
	if found.probe.Listing == nil {
		return nil, invalid("This is one video, not a list.")
	}
	entries, err := s.showEntries(r.Context(), *found.probe.Listing, (number-1)*entriesShown)
	return page{entries, Meta{Total: len(found.probe.Listing.Entries), Page: number, PerPage: entriesShown}}, err
}

func readPick(asked Pick) (queue.Pick, error) {
	pick := queue.Pick{What: queue.What(asked.What), Newest: asked.Newest, Chosen: asked.Entries, Again: asked.Again}
	if asked.Since != "" {
		since, err := time.Parse(time.DateOnly, asked.Since)
		if err != nil {
			return pick, invalid("Write the date as a year, month and day, such as 2026-12-27.")
		}
		pick.Since = since
	}
	return pick, nil
}

func readSkip(asked *Skip) (model.Skip, error) {
	if asked == nil {
		return model.Skip{}, nil
	}
	skip := model.Skip{Shorts: asked.Shorts, Replays: asked.Replays, MembersOnly: asked.MembersOnly,
		ShorterThan: time.Duration(asked.ShorterThanSeconds) * time.Second, LongerThan: time.Duration(asked.LongerThanSeconds) * time.Second}
	if asked.ShorterThanSeconds < 0 || asked.LongerThanSeconds < 0 || asked.ShorterThanSeconds > longest || asked.LongerThanSeconds > longest {
		return skip, invalid("Write a length to skip in whole minutes, or leave it empty.")
	}
	if skip.LongerThan > 0 && skip.LongerThan < skip.ShorterThan {
		return skip, invalid("Those two lengths skip every video. Make the longer one longer, or empty one of them.")
	}
	for _, word := range asked.Words {
		if word = strings.TrimSpace(word); word == "" {
			continue
		}
		if utf8.RuneCountInString(word) > longestWord || len(skip.Words) == mostWords {
			return skip, invalid(fmt.Sprintf("Use at most %d words or phrases to skip, each up to %d letters long.", mostWords, longestWord))
		}
		skip.Words = append(skip.Words, word)
	}
	return skip, nil
}

func showSkip(skip model.Skip) Skip {
	return Skip{Shorts: skip.Shorts, Replays: skip.Replays, MembersOnly: skip.MembersOnly, Words: append([]string{}, skip.Words...),
		ShorterThanSeconds: int64(skip.ShorterThan.Seconds()), LongerThanSeconds: int64(skip.LongerThan.Seconds())}
}

// ---- Adding ----

func (s *Server) postShow(_ http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[AddShowRequest](r)
	if err != nil {
		return nil, err
	}
	found, err := s.recall(wanted.LookupID)
	if err != nil {
		return nil, err
	}
	if found.probe.Listing == nil {
		return nil, invalid("This is one video, not a channel or playlist.")
	}
	pick, err := readPick(wanted.Pick)
	if err != nil {
		return nil, err
	}
	skip, err := readSkip(wanted.Skip)
	if err != nil {
		return nil, err
	}
	decision, _, err := s.decide(r.Context(), found.probe, wanted.LibraryID)
	if err != nil {
		return nil, err
	}
	if err := s.checkProfile(r.Context(), wanted.ProfileID); err != nil {
		return nil, err
	}
	show, tally, err := s.Queue.AddShow(r.Context(), queue.NewShow{Listing: *found.probe.Listing, Pick: pick, ProfileID: wanted.ProfileID,
		Route: store.Route{LibraryID: decision.LibraryID, RuleID: decision.RuleID, Reason: decision.Text}, Subscribe: wanted.Subscribe, Skip: skip})
	if err != nil {
		return nil, err
	}
	added := AddedShow{Counts: PickCount{New: len(tally.Added), Have: tally.Have, Queued: tally.Queued, Removed: tally.Removed}}
	if show.Subscribed {
		added.SubscriptionID = show.ID
	}
	return added, nil
}

// ---- Subscriptions ----

func (s *Server) getSubscriptions(_ http.ResponseWriter, r *http.Request) (any, error) {
	shows, err := s.Store.ListSubscriptions(r.Context())
	if err != nil {
		return nil, err
	}
	return s.showSubscriptions(r.Context(), shows, latestInList)
}

func (s *Server) showSubscriptions(ctx context.Context, shows []store.Show, latest int) ([]Subscription, error) {
	totals, err := s.Store.TotalsByShow(ctx)
	if err != nil {
		return nil, err
	}
	places, err := s.Store.ShowPlaces(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.newView(ctx)
	if err != nil {
		return nil, err
	}
	shown := make([]Subscription, len(shows))
	for i, show := range shows {
		total := totals[show.ID]
		shown[i] = Subscription{
			ID: show.ID, Title: show.Listing.Title, Source: show.Listing.Source, Site: show.Listing.Site, URL: show.Listing.URL,
			LibraryID: show.LibraryID, ProfileID: show.ProfileID, Paused: show.Paused,
			Skip: showSkip(show.Skip), KeepLast: show.Keep.Last, KeepDays: show.Keep.Days, DeleteUnwatched: show.Keep.Unwatched, Checking: s.Queue.IsChecking(show.ID),
			EveryHours: int(queue.CheckEvery(show.Listing).Hours()), Problem: show.Problem, ItemCount: total.Items,
			LeftOut:      LeftOut{Members: total.LeftOut[store.LeftOutMembers], Skipped: total.LeftOut[store.LeftOutSkipped], NoRoom: total.LeftOut[store.LeftOutNoRoom]},
			MembersCount: total.MembersOnly, LoginSite: show.LoginSite, WaitingCount: total.Waiting, NewCount: total.Recent, SizeBytes: total.Bytes,
		}
		if place, isFiled := places[show.ID]; isFiled {
			shown[i].Watch = &ShowPlace{LibraryID: place.LibraryID, Key: place.SeriesKey}
		}
		if !show.CheckedAt.IsZero() {
			shown[i].CheckedAt = &show.CheckedAt
		}
		if !show.NextCheckAt.IsZero() && !show.Paused {
			shown[i].NextCheck = &show.NextCheckAt
		}
		items, err := s.Store.ListItems(ctx, store.ItemQuery{ShowID: show.ID, LastChanged: true, Limit: latest})
		if err != nil {
			return nil, err
		}
		if shown[i].Latest, err = v.items(ctx, items); err != nil {
			return nil, err
		}
	}
	return shown, nil
}

func (s *Server) getSubscription(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return s.subscription(r.Context(), id)
}

func (s *Server) subscription(ctx context.Context, id int64) (any, error) {
	show, err := s.subscribed(ctx, id)
	if err != nil {
		return nil, err
	}
	shown, err := s.showSubscriptions(ctx, []store.Show{show}, latestShown)
	if err != nil {
		return nil, err
	}
	// This compares its videos with each other, which would add up in the list.
	if show.Keep.Last > 0 {
		if _, shown[0].UnclearCount, err = s.Store.ListSpare(ctx, show, nil); err != nil {
			return nil, err
		}
	}
	return shown[0], nil
}

func (s *Server) subscribed(ctx context.Context, id int64) (store.Show, error) {
	show, err := s.Store.GetShow(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !show.Subscribed {
		return show, notFound("You are not subscribed to this any more.")
	}
	return show, err
}

func (s *Server) putSubscription(_ http.ResponseWriter, r *http.Request) (any, error) {
	// All of the body comes first: it may take its time, and the subscription may change meanwhile.
	wanted, err := decode[SubscriptionChange](r)
	if err != nil {
		return nil, err
	}
	return s.changeSubscription(r, func(ctx context.Context, show store.Show) error {
		if err := s.checkChange(ctx, wanted); err != nil {
			return err
		}
		next := show
		if err := wanted.apply(&next); err != nil {
			return err
		}
		mayDelete := next.Keep != show.Keep || show.Paused && !next.Paused
		if mayDelete {
			if err := s.checkAgreed(ctx, next, wanted.Agreed); err != nil {
				return err
			}
		}
		return s.Store.ChangeSubscription(ctx, show.ID, func(now *store.Show) error {
			if mayDelete && (now.Keep != show.Keep || now.Paused != show.Paused) {
				return conflict("Someone else has just changed this subscription. Nothing was changed. Look at it and try again.")
			}
			return wanted.apply(now)
		})
	})
}

// checkChange checks what a change refers to.
func (s *Server) checkChange(ctx context.Context, wanted SubscriptionChange) error {
	if wanted.LibraryID != nil {
		if _, err := s.Store.GetLibrary(ctx, *wanted.LibraryID); errors.Is(err, store.ErrNotFound) {
			return invalid("That library does not exist any more. Choose another one.")
		} else if err != nil {
			return err
		}
	}
	if wanted.ProfileID != nil {
		return s.checkProfile(ctx, *wanted.ProfileID)
	}
	return nil
}

// apply puts what is named into show.
func (c SubscriptionChange) apply(show *store.Show) (err error) {
	set(&show.LibraryID, c.LibraryID)
	set(&show.ProfileID, c.ProfileID)
	set(&show.Paused, c.Paused)
	if c.Skip != nil {
		if show.Skip, err = readSkip(c.Skip); err != nil {
			return err
		}
	}
	if c.Keep != nil {
		return c.Keep.apply(&show.Keep)
	}
	return nil
}

func (k KeepRequest) apply(keep *store.Keep) error {
	set(&keep.Last, k.KeepLast)
	set(&keep.Days, k.KeepDays)
	set(&keep.Unwatched, k.DeleteUnwatched)
	if keep.Last < 0 || keep.Last > mostKept || keep.Days < 0 || keep.Days > mostKeptDays {
		return invalid("Keep at least 1 video or 1 day, or keep everything.")
	}
	return nil
}

func set[T any](field *T, value *T) {
	if value != nil {
		*field = *value
	}
}

// checkAgreed refuses limits that would delete a video nobody agreed to.
func (s *Server) checkAgreed(ctx context.Context, show store.Show, agreed []int64) error {
	comes, err := s.previewKeep(ctx, show)
	if err != nil {
		return err
	}
	for _, video := range comes.Videos {
		if !slices.Contains(agreed, video.ItemID) {
			return &failure{http.StatusConflict, Error{Code: codeConflict, Keep: &comes,
				Message: "This would delete videos that you have not agreed to. Nothing was changed. Look at the list and choose."}}
		}
	}
	return nil
}

func (s *Server) previewKeep(ctx context.Context, show store.Show) (KeepPreview, error) {
	excess, unclear, err := s.Queue.Excess(ctx, show)
	comes := KeepPreview{Videos: make([]DoomedVideo, len(excess)), UnclearCount: unclear}
	for i, one := range excess {
		comes.SizeBytes += one.Bytes
		comes.Videos[i] = DoomedVideo{ItemID: one.ItemID, Title: one.Title}
		if !one.PublishedAt.IsZero() {
			comes.Videos[i].PublishedAt = &one.PublishedAt
		}
	}
	return comes, err
}

func (s *Server) postKeepPreview(_ http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[KeepRequest](r)
	if err != nil {
		return nil, err
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	show, err := s.subscribed(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if err := wanted.apply(&show.Keep); err != nil {
		return nil, err
	}
	return s.previewKeep(r.Context(), show)
}

func (s *Server) postCheck(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.changeSubscription(r, func(ctx context.Context, show store.Show) error { return s.Queue.CheckNow(ctx, show.ID) })
}

// changeSubscription changes one and answers with how it is then.
func (s *Server) changeSubscription(r *http.Request, change func(context.Context, store.Show) error) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	show, err := s.subscribed(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if err := change(r.Context(), show); err != nil {
		return nil, err
	}
	s.Queue.Changes.Shows()
	s.Queue.Changes.Setup()
	s.Queue.WakeChecks()
	s.Queue.Tidy()
	return s.subscription(r.Context(), id)
}

func (s *Server) deleteSubscription(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if _, err := s.subscribed(r.Context(), id); err != nil {
		return nil, err
	}
	if err := s.Store.Unsubscribe(r.Context(), id); err != nil {
		return nil, err
	}
	s.Queue.Changes.Shows()
	s.Queue.Changes.Setup()
	return nil, nil
}

// readPage reads "page" from the address, which counts from 1.
func readPage(r *http.Request) (int, error) {
	text := r.URL.Query().Get("page")
	if text == "" {
		return 1, nil
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 || number > 1_000_000 {
		return 0, invalid("The page must be a number from 1.")
	}
	return number, nil
}
