// Finding out what a link is, and showing where it would go.
package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/routing"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	lookupKept = 10 * time.Minute
	lookupsMax = 100 // answers kept; the oldest goes first
	// lookupsAtOnce is apart from the queue's own limit, so that a busy queue never blocks the paste
	// box. lookupsWaiting bounds how many different links may wait for a turn.
	lookupsAtOnce  = 2
	lookupsWaiting = 16
	// lookupLimit leaves room for a channel with thousands of videos, at about 100 a second.
	lookupLimit = 3 * time.Minute
	// lookupAnswer covers the wait for a turn as well.
	lookupAnswer = 5 * time.Minute

	entriesShown = 100 // on a page
)

// lookup is one link's answer from yt-dlp. It does not change once made.
type lookup struct {
	id    string
	probe model.Probe
	until time.Time
}

// flight is a lookup under way. The fields after done may be read once it is closed.
type flight struct {
	done  chan struct{}
	found *lookup
	err   error
}

// lookups remembers recent answers, and asks a site only once however often a link is pasted.
type lookups struct {
	probe  func(ctx context.Context, link string) (model.Probe, error)
	ctx    context.Context // ends with the server; a browser that leaves does not end a lookup
	stop   context.CancelFunc
	places chan struct{}

	mu      sync.Mutex
	byID    map[string]*lookup
	byURL   map[string]*lookup
	flights map[string]*flight
	order   []*lookup // oldest first
	keys    map[*lookup]string
}

func newLookups(probe func(context.Context, string) (model.Probe, error)) *lookups {
	ctx, stop := context.WithCancel(context.Background())
	return &lookups{
		probe: probe, ctx: ctx, stop: stop, places: make(chan struct{}, lookupsAtOnce),
		byID: map[string]*lookup{}, byURL: map[string]*lookup{}, flights: map[string]*flight{}, keys: map[*lookup]string{},
	}
}

// get returns an earlier answer by its ID.
func (l *lookups) get(id string) (*lookup, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expire(time.Now())
	found, ok := l.byID[id]
	return found, ok
}

// find returns the answer for a link, asking the site if needed.
func (l *lookups) find(ctx context.Context, link string) (*lookup, error) {
	parsed, err := ytdlp.ParseURL(strings.TrimSpace(link))
	if err != nil {
		return nil, invalid(queue.Sentence(err))
	}
	key := parsed.String()
	l.mu.Lock()
	l.expire(time.Now())
	if found := l.byURL[key]; found != nil {
		l.mu.Unlock()
		return found, nil
	}
	current := l.flights[key]
	if current == nil {
		if len(l.flights) >= lookupsWaiting {
			l.mu.Unlock()
			return nil, &failure{http.StatusTooManyRequests, Error{Code: codeRateLimited,
				Message: "dlish is looking up many links already. Try again in a moment."}}
		}
		current = &flight{done: make(chan struct{})}
		l.flights[key] = current
		go l.fly(key, current)
	}
	l.mu.Unlock()
	select {
	case <-current.done:
		return current.found, current.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *lookups) fly(key string, current *flight) {
	defer close(current.done)
	var probe model.Probe
	var err error
	select {
	case l.places <- struct{}{}:
		ctx, cancel := context.WithTimeout(l.ctx, lookupLimit)
		probe, err = l.probe(ctx, key)
		cancel()
		<-l.places
	case <-l.ctx.Done():
		err = l.ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.flights, key)
	if err != nil {
		current.err = lookupFailure(err)
		return
	}
	// The letter keeps these IDs apart from items', as thumbnails take either.
	current.found = &lookup{id: "l" + rand.Text(), probe: probe, until: time.Now().Add(lookupKept)}
	l.byID[current.found.id], l.byURL[key], l.keys[current.found] = current.found, current.found, key
	l.order = append(l.order, current.found)
	l.expire(time.Now())
}

// expire forgets old answers. It needs mu.
func (l *lookups) expire(now time.Time) {
	for len(l.order) > 0 && (len(l.order) > lookupsMax || !now.Before(l.order[0].until)) {
		oldest := l.order[0]
		delete(l.byID, oldest.id)
		delete(l.byURL, l.keys[oldest])
		delete(l.keys, oldest)
		l.order = l.order[1:]
	}
}

func lookupFailure(err error) error {
	var failed *ytdlp.Error
	body := Error{Code: codeLookupFailed}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		body.Class, body.Message = model.ErrNetwork, "The site took too long to answer."
	case errors.Is(err, context.Canceled):
		body.Class, body.Message = model.ErrNetwork, "dlish is stopping. Try again in a moment."
	case errors.As(err, &failed):
		body.Class, body.Message, body.Detail = failed.Class, failed.Message, failed.Raw
	default:
		return err
	}
	return &failure{http.StatusUnprocessableEntity, body}
}

// ---- Handlers ----

func (s *Server) postLookup(w http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[LookupRequest](r)
	if err != nil {
		return nil, err
	}
	setDeadlines(w, lookupAnswer)
	found, err := s.lookups.find(r.Context(), wanted.URL)
	if err != nil {
		return nil, err
	}
	return s.describe(r.Context(), found, wanted.LibraryID)
}

func (s *Server) postPreview(_ http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[PreviewRequest](r)
	if err != nil {
		return nil, err
	}
	found, err := s.recall(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	answer, err := s.describe(r.Context(), found, wanted.LibraryID)
	if err != nil || wanted.Pick == nil || found.probe.Listing == nil {
		return answer, err
	}
	pick, err := readPick(*wanted.Pick)
	if err != nil {
		return nil, err
	}
	// A choice that is not finished, such as no ticks yet, comes to nothing and is no error here.
	answer.Picked = &PickCount{}
	if pick.Check(len(found.probe.Listing.Entries), pick.What == queue.PickNone) != nil {
		return answer, nil
	}
	skip, err := readSkip(wanted.Skip)
	if err != nil {
		return nil, err
	}
	count, err := s.Queue.CountPick(r.Context(), *found.probe.Listing, pick, skip)
	answer.Picked = &PickCount{New: count.New, IsLimit: count.IsLimit, Have: count.Have, Queued: count.Queued, Removed: count.Removed,
		Skipped: count.Skipped}
	return answer, err
}

func (s *Server) recall(id string) (*lookup, error) {
	if found, ok := s.lookups.get(id); ok {
		return found, nil
	}
	return nil, notFound("dlish looked this link up a while ago and has forgotten the answer. Look it up again.")
}

// describe answers what a link is and where it would go now, by today's rules and names.
func (s *Server) describe(ctx context.Context, found *lookup, libraryID int64) (Lookup, error) {
	answer := Lookup{ID: found.id}
	decision, library, err := s.decide(ctx, found.probe, libraryID)
	if err != nil {
		return answer, err
	}
	answer.Decision = decision
	thumbnail := prefix + "/thumbnails/" + found.id
	if found.probe.Media == nil {
		return s.describeListing(ctx, answer, *found.probe.Listing, thumbnail, library)
	}
	media := *found.probe.Media
	if media.LiveStatus == model.LiveNow || media.LiveStatus == model.LiveUpcoming {
		owner, err := s.Store.RecordingSlot(ctx)
		if err != nil {
			return answer, err
		}
		answer.Recording = owner != 0
	}
	shown := showMedia(media, thumbnail)
	answer.Media = &shown

	var known *store.Item
	item, err := s.Store.FindItem(ctx, media.Extractor, media.ID)
	if err == nil {
		if item, err = s.Queue.CheckStillThere(ctx, item); err != nil {
			return answer, err
		}
		existing, err := s.showItem(ctx, item)
		if err != nil {
			return answer, err
		}
		known, answer.Existing = &item, &existing
	} else if !errors.Is(err, store.ErrNotFound) {
		return answer, err
	}
	plan, err := s.Queue.Preview(ctx, media, known, library, 0)
	if err != nil {
		return answer, err
	}
	answer.Destination = showDestination(library, plan.MediaPath())
	return answer, nil
}

// decide applies the rules, or a person's own choice of library.
func (s *Server) decide(ctx context.Context, probe model.Probe, libraryID int64) (Decision, model.Library, error) {
	rules, err := s.Store.ListRules(ctx)
	if err != nil {
		return Decision{}, model.Library{}, err
	}
	libraries, err := s.Store.ListLibraries(ctx)
	if err != nil {
		return Decision{}, model.Library{}, err
	}
	byID, fallback := map[int64]model.Library{}, int64(0)
	for _, library := range libraries {
		byID[library.ID] = library
		if library.IsDefault {
			fallback = library.ID
		}
	}
	source := model.SourceOneOff
	if probe.Listing != nil {
		source = probe.Listing.Source
	}
	routed := routing.Evaluate(probe.Media, source, probe.Listing, rules, fallback)
	// A specific rule for the pasted video wins. Otherwise use its channel’s library.
	if m := probe.Media; routed.RuleID == 0 && m != nil && (m.LiveStatus == model.LiveNow || m.LiveStatus == model.LiveUpcoming) {
		routed = routing.Evaluate(m, model.SourceChannel, nil, rules, fallback)
	}
	decision := Decision{LibraryID: routed.LibraryID, RuleID: routed.RuleID, Text: routed.Text, Verdicts: []Verdict{}}
	for _, verdict := range routed.Verdicts {
		decision.Verdicts = append(decision.Verdicts, Verdict{
			RuleID: verdict.RuleID, LibraryID: verdict.LibraryID, Outcome: string(verdict.Outcome), Text: verdict.Text})
	}
	if libraryID != 0 {
		decision.LibraryID, decision.RuleID, decision.Overridden = libraryID, 0, true
		decision.Text = "You chose this library."
	}
	library, known := byID[decision.LibraryID]
	if !known {
		return decision, library, invalid("That library does not exist any more. Choose another one.")
	}
	return decision, library, nil
}

func showDestination(library model.Library, mediaPath string) *Destination {
	folder, file := path.Split(mediaPath)
	folders := []string{}
	if folder = strings.Trim(folder, "/"); folder != "" {
		folders = strings.Split(folder, "/")
	}
	return &Destination{Root: library.Path, Folders: folders, FileName: file}
}
