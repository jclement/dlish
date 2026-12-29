// Videos and their downloads.
package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
)

const (
	itemsPerPage = 50
	homeJobs     = 200 // of each kind
	homeQueued   = 50  // a backfill can have thousands, and Home shows only the next few
	homeArrived  = 12
)

// ---- Showing ----

// view turns stored items into what the interface shows, with the facts they share read once.
type view struct {
	recording int64
	server    *Server
	libraries map[int64]model.Library
	pauses    map[string]time.Time
	subPauses map[string]time.Time // for searches for subtitles only
	health    map[int64]queue.LibraryHealth
	held      map[int64]string // the site each held show waits for
}

func (s *Server) newView(ctx context.Context) (*view, error) {
	libraries, err := s.Store.ListLibraries(ctx)
	if err != nil {
		return nil, err
	}
	pauses, err := s.Store.SitePauses(ctx)
	if err != nil {
		return nil, err
	}
	subPauses, err := s.Store.SubtitlePauses(ctx)
	if err != nil {
		return nil, err
	}
	held, err := s.Store.HeldShows(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := s.Store.RecordingSlot(ctx)
	if err != nil {
		return nil, err
	}
	v := &view{server: s, recording: owner, libraries: map[int64]model.Library{}, pauses: pauses, subPauses: subPauses, health: s.Queue.Health(), held: held}
	for _, library := range libraries {
		v.libraries[library.ID] = library
	}
	return v, nil
}

func (v *view) item(ctx context.Context, item store.Item) (Item, error) {
	shown := Item{
		ID: item.ID, Media: showMedia(item.Media, prefix+"/thumbnails/"+strconv.FormatInt(item.ID, 10)), State: item.State,
		LibraryID: item.Route.LibraryID, RouteReason: item.Route.Reason, AddedAt: item.CreatedAt, Files: []File{},
	}
	// The job comes first: if it ends meanwhile, what it left behind is read after that. The other way round the item
	// would look finished without it.
	job, err := v.server.Store.OpenJob(ctx, item.ID)
	if err == nil {
		shown.Job = v.job(job, item)
	} else if !errors.Is(err, store.ErrNotFound) {
		return shown, err
	}
	files, err := v.server.Store.ListFiles(ctx, item.ID)
	if err != nil {
		return shown, err
	}
	for _, file := range files {
		shown.Files = append(shown.Files, File{
			Path: filepath.Join(v.libraries[file.LibraryID].Path, filepath.FromSlash(file.Path)), Kind: file.Kind, SizeBytes: file.Size})
	}
	missing, err := v.server.Store.ListMissingSubtitles(ctx, item.ID)
	if err != nil {
		return shown, err
	}
	if shown.IsDoomed, err = v.server.Store.IsDoomed(ctx, item.ID); err != nil {
		return shown, err
	}
	shown.NoSubtitles, shown.LostSubtitles = missing.None, missing.Lost
	return shown, nil
}

func (v *view) job(job store.Job, item store.Item) *Job {
	shown := &Job{ID: job.ID, ItemID: job.ItemID, Kind: job.Kind, State: job.State, Attempt: job.Attempt,
		Class: job.ErrorClass, Error: job.ErrorText, Detail: job.ErrorDetail,
		Site: job.Site, Behind: job.Priority < store.PriorityPasted, Noted: job.IsNoted}
	if job.Site == store.RecordingSite {
		shown.Kind = "recording"
		shown.Site = item.Media.Site
		if rec := item.Media.Recording; rec != nil {
			shown.Site = rec.Site
		}
		if job.State != model.JobRunning && v.health[item.Route.LibraryID].Problem == "" {
			shown.RecordedBytes, _ = queue.RecordedBytes(v.libraries[item.Route.LibraryID], job.ID, item.Media)
		}
	}
	if job.State == model.JobQueued || job.State == model.JobWaiting {
		if shown.Held = v.health[item.Route.LibraryID].Problem; shown.Held == "" && shown.Behind && v.held[item.ShowID] == job.Site {
			shown.Held = job.Site + " shows the videos of this list only to people who are signed in."
		}
		if job.Site == store.RecordingSite && shown.Held == "" && v.recording != 0 && v.recording != job.ID {
			shown.Held = "Another recording is in progress. This one starts after it."
		}
		next := job.RunAfter
		if pause := v.pauses[shown.Site]; pause.After(next) && (item.Media.Recording == nil || !item.Media.Recording.Finish) {
			next = pause
		}
		if pause := v.subPauses[job.Site]; job.Kind == store.JobSubtitles && pause.After(next) {
			next = pause
		}
		if next.After(time.Now()) {
			shown.RunAfter = &next
		}
	}
	if progress, running := v.server.Queue.Progress(job.ID); running && job.State == model.JobRunning {
		shown.Progress = &Progress{
			LiveSeconds: int64(progress.LiveAge.Seconds()), ElapsedSeconds: int64(progress.Elapsed.Seconds()), Stage: progress.Stage, DownloadedBytes: progress.Downloaded, TotalBytes: progress.Total, Percent: progress.Percent,
			BytesPerSecond: progress.BytesPerSecond, ETASeconds: int64(progress.ETA.Seconds()),
		}
	}
	return shown
}

func (s *Server) showItem(ctx context.Context, item store.Item) (Item, error) {
	v, err := s.newView(ctx)
	if err != nil {
		return Item{}, err
	}
	return v.item(ctx, item)
}

func (s *Server) itemByID(ctx context.Context, id int64) (any, error) {
	item, err := s.Store.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.showItem(ctx, item)
}

func showMedia(media model.Media, thumbnail string) Media {
	shown := Media{
		Extractor: media.Extractor, VideoID: media.ID, URL: media.URL, Site: media.Site, Title: media.Title,
		Description: media.Description, Channel: media.Channel, ChannelID: media.ChannelID,
		DurationSeconds: int64(media.Duration.Seconds()), Kind: media.Kind, LiveStatus: media.LiveStatus, SizeBytes: media.SizeBytes,
	}
	shown.Partial = media.Partial
	shown.Late = media.Recording != nil && media.Recording.Late
	if !media.StartsAt.IsZero() {
		shown.StartsAt = &media.StartsAt
	}
	if !media.PublishedAt.IsZero() {
		shown.PublishedAt = &media.PublishedAt
	}
	if media.Thumbnail != "" {
		shown.Thumbnail = thumbnail
	}
	return shown
}

// ---- Handlers ----

func (s *Server) getHome(_ http.ResponseWriter, r *http.Request) (any, error) {
	v, err := s.newView(r.Context())
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	home := Home{NeedsYou: []Item{}, Downloading: []Item{}, Waiting: []Item{}, Arrived: []Item{}}
	var later []Item
	for list, wanted := range map[*[]Item]struct {
		state model.JobState
		limit int
	}{
		&home.NeedsYou:    {model.JobNeedsUser, homeJobs},
		&home.Downloading: {model.JobRunning, homeJobs},
		&home.Waiting:     {model.JobQueued, homeQueued},
		&later:            {model.JobWaiting, homeJobs},
	} {
		if *list, err = v.jobs(ctx, wanted.limit, wanted.state); err != nil {
			return nil, err
		}
	}
	home.Waiting = append(home.Waiting, later...)
	if home.QueuedCount, err = s.Store.CountJobs(ctx, model.JobQueued); err != nil {
		return nil, err
	}
	if home.Holds, err = v.holds(ctx); err != nil {
		return nil, err
	}
	arrived, err := s.Store.ListItems(ctx, store.ItemQuery{
		States: []model.ItemState{model.ItemHave}, LastChanged: true, Limit: homeArrived})
	if err != nil {
		return nil, err
	}
	home.Arrived, err = v.items(ctx, arrived)
	return home, err
}

// holds says what keeps downloads from starting, and how many. The queue is too long to show each.
func (v *view) holds(ctx context.Context) ([]Hold, error) {
	waiting, err := v.server.Store.CountWaiting(ctx)
	if err != nil {
		return nil, err
	}
	holds := []Hold{}
	add := func(hold Hold) {
		for i := range holds {
			if holds[i].LibraryID == hold.LibraryID && holds[i].Site == hold.Site {
				holds[i].Count += hold.Count
				return
			}
		}
		holds = append(holds, hold)
	}
	for _, some := range waiting {
		if problem := v.health[some.LibraryID].Problem; problem != "" {
			add(Hold{Count: some.Count, LibraryID: some.LibraryID, Problem: problem})
		} else if some.IsHeld {
			add(Hold{Count: some.Count, Site: some.Site})
		}
	}
	return holds, nil
}

// jobs returns the items with a job in a state, in the order they run.
func (v *view) jobs(ctx context.Context, limit int, state model.JobState) ([]Item, error) {
	jobs, err := v.server.Store.NextJobs(ctx, limit, state)
	if err != nil {
		return nil, err
	}
	items := make([]store.Item, 0, len(jobs))
	for _, job := range jobs {
		item, err := v.server.Store.GetItem(ctx, job.ItemID)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return v.items(ctx, items)
}

func (v *view) items(ctx context.Context, items []store.Item) ([]Item, error) {
	shown := make([]Item, 0, len(items))
	for _, item := range items {
		one, err := v.item(ctx, item)
		if err != nil {
			return nil, err
		}
		shown = append(shown, one)
	}
	return shown, nil
}

func (s *Server) getItems(_ http.ResponseWriter, r *http.Request) (any, error) {
	query, number, err := readItemQuery(r)
	if err != nil {
		return nil, err
	}
	total, err := s.Store.CountItems(r.Context(), query)
	if err != nil {
		return nil, err
	}
	items, err := s.Store.ListItems(r.Context(), query)
	if err != nil {
		return nil, err
	}
	v, err := s.newView(r.Context())
	if err != nil {
		return nil, err
	}
	shown, err := v.items(r.Context(), items)
	return page{shown, Meta{Total: total, Page: number, PerPage: itemsPerPage}}, err
}

func readItemQuery(r *http.Request) (query store.ItemQuery, number int, err error) {
	asked := r.URL.Query()
	query = store.ItemQuery{Search: strings.TrimSpace(asked.Get("q")), Limit: itemsPerPage}
	if states := asked.Get("state"); states != "" {
		for state := range strings.SplitSeq(states, ",") {
			query.States = append(query.States, model.ItemState(state))
		}
	}
	if library := asked.Get("library"); library != "" {
		if query.LibraryID, err = strconv.ParseInt(library, 10, 64); err != nil {
			return query, 0, invalid("The library must be a number.")
		}
	}
	if number, err = readPage(r); err != nil {
		return query, 0, err
	}
	query.Offset = (number - 1) * itemsPerPage
	return query, number, nil
}

func (s *Server) getItem(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return s.itemByID(r.Context(), id)
}

func (s *Server) getDeletePreview(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	doomed, err := s.Queue.PreviewDelete(r.Context(), id)
	if err != nil {
		return nil, err
	}
	shown := DeletePreview{Goes: []File{}, Stays: []File{}, Missing: []File{}}
	for _, one := range doomed {
		file := File{Path: one.Path, Kind: one.File.Kind, SizeBytes: one.File.Size}
		switch one.Fate {
		case filing.FateGoes:
			shown.Goes = append(shown.Goes, file)
			shown.IsUnsure = shown.IsUnsure || one.File.IsUnsure
		case filing.FateStays:
			shown.Stays = append(shown.Stays, file)
		case filing.FateGone:
			shown.Missing = append(shown.Missing, file)
		}
	}
	return shown, nil
}

func (s *Server) deleteItem(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	ctx := context.WithoutCancel(r.Context())
	deleted, err := s.Queue.Delete(ctx, id)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	shown, err := s.showItem(ctx, item)
	return DeletedItem{Item: shown, Left: append([]string{}, deleted.Left...), Problem: deleted.Problem}, err
}

// postMissing takes a video whose files are gone off the list of what is on disk.
func (s *Server) postMissing(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := s.Queue.TakeOff(r.Context(), id); err != nil {
		return nil, err
	}
	item, err := s.Store.GetItem(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return s.showItem(r.Context(), item)
}

func (s *Server) postItem(_ http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[AddRequest](r)
	if err != nil {
		return nil, err
	}
	found, err := s.recall(wanted.LookupID)
	if err != nil {
		return nil, err
	}
	if found.probe.Media == nil {
		return nil, invalid("This is a whole channel or playlist, not one video. Add it as a show.")
	}
	decision, _, err := s.decide(r.Context(), found.probe, wanted.LibraryID)
	if err != nil {
		return nil, err
	}
	if err := s.checkProfile(r.Context(), wanted.ProfileID); err != nil {
		return nil, err
	}
	route := store.Route{LibraryID: decision.LibraryID, RuleID: decision.RuleID, Reason: decision.Text}
	add := s.Queue.Add
	if wanted.Record {
		add = s.Queue.Record
	}
	item, err := add(r.Context(), *found.probe.Media, route, wanted.ProfileID, wanted.Again)
	if err != nil {
		return nil, err
	}
	return s.showItem(r.Context(), item)
}

// checkProfile refuses a quality that is gone. Zero, the library's own, is always there.
func (s *Server) checkProfile(ctx context.Context, id int64) error {
	if id == 0 {
		return nil
	}
	_, err := s.Store.GetProfile(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return invalid("That quality does not exist any more. Choose another one.")
	}
	return err
}

func (s *Server) postRetry(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.changeJob(r, s.Queue.Retry)
}

// postSignInRetry tries a site's downloads again that wait for someone to sign in there.
func (s *Server) postSignInRetry(_ http.ResponseWriter, r *http.Request) (any, error) {
	// Any name will do, also one without a dot: it is only compared.
	site := strings.ToLower(strings.TrimSpace(r.PathValue("site")))
	return nil, s.Queue.RetrySignIn(context.WithoutCancel(r.Context()), site, false)
}

func (s *Server) postStop(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.changeJob(r, s.Queue.StopAndKeep)
}

func (s *Server) postCancel(_ http.ResponseWriter, r *http.Request) (any, error) {
	if n, err := strconv.ParseInt(r.URL.Query().Get("discard_bytes"), 10, 64); err == nil && n > 0 {
		return s.changeJob(r, func(ctx context.Context, id int64) error { return s.Queue.Discard(ctx, id, n) })
	}
	return s.changeJob(r, s.Queue.Cancel)
}

func (s *Server) changeJob(r *http.Request, change func(context.Context, int64) error) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	// Once begun it is finished, even if the browser leaves.
	ctx := context.WithoutCancel(r.Context())
	if err := change(ctx, id); err != nil {
		return nil, err
	}
	job, err := s.Store.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.itemByID(ctx, job.ItemID)
}

// ---- Status and the queue ----

func (s *Server) getStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.status(r.Context())
}

func (s *Server) status(ctx context.Context) (Status, error) {
	libraries, err := s.Store.ListLibraries(ctx)
	if err != nil {
		return Status{}, err
	}
	versions := s.Versions.Status()
	updating, problem := s.Queue.UpdateStatus()
	status := Status{
		Version: s.Version, Paused: s.Queue.Paused(), Libraries: []LibraryHealth{},
		Ytdlp: YtdlpStatus{Current: versions.Current, Channel: string(versions.Channel), Pinned: versions.Pinned,
			Updating: updating, Problem: problem},
	}
	health := s.Queue.Health()
	for _, library := range libraries {
		state := health[library.ID]
		status.Libraries = append(status.Libraries, LibraryHealth{
			LibraryID: library.ID, Problem: state.Problem, FreeBytes: state.FreeBytes, TotalBytes: state.TotalBytes})
	}
	report, err := s.Store.MoveReport(ctx)
	if err != nil {
		return Status{}, err
	}
	if report.Total > 0 {
		status.Moving = &Moving{Deferred: report.Deferred, Total: report.Total, Moved: report.Moved, Waiting: report.Waiting, Problems: orEmpty(report.Problems)}
		if report.Waiting > 0 {
			status.Moving.Problem = s.Queue.MoveProblem()
		}
	}
	status.Deleting, err = s.deleting(ctx)
	return status, err
}

// thenStatus answers with the status after a change.
func (s *Server) thenStatus(ctx context.Context, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return s.status(ctx)
}

func (s *Server) postPause(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.Pause(r.Context()))
}

func (s *Server) postResume(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.Resume(r.Context()))
}

func (s *Server) postUpdate(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.UpdateNow())
}

func (s *Server) postRollback(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.RollBack(context.WithoutCancel(r.Context())))
}

// sentences makes the joined errors of a validator readable.
func sentences(err error) string {
	lines := strings.Split(err.Error(), "\n")
	for i, line := range lines {
		lines[i] = queue.Sentence(errors.New(line))
	}
	return strings.Join(lines, " ")
}
