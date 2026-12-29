package queue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const liveLimit = 12 * time.Hour

func checkStart(m model.Media) error {
	if err := validStart(m); err != nil {
		return err
	}
	if time.Since(m.StartsAt) >= liveLimit {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "This stream has already run for 12 hours. dlish records only the first 12 hours."}
	}
	return nil
}

func validStart(m model.Media) error {
	if m.StartsAt.IsZero() {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "The site didn't say when this stream started. dlish can't record it."}
	}
	if m.StartsAt.After(time.Now().Add(time.Minute)) {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "The site gave a start time in the future for a stream that is already live."}
	}
	return nil
}

// StopAndKeep ends only capture. The worker keeps its lease and finishes
// normally, even if the container restarts just after the stop.
func (q *Queue) StopAndKeep(ctx context.Context, id int64) error {
	q.control.Lock()
	defer q.control.Unlock()
	job, err := q.Store.GetJob(ctx, id)
	if err != nil {
		return err
	}
	if job.Site != store.RecordingSite || job.State != model.JobRunning && job.State != model.JobNeedsUser && job.State != model.JobQueued && job.State != model.JobWaiting {
		return store.ErrNotFound
	}
	item, err := q.Store.GetItem(ctx, job.ItemID)
	if err != nil {
		return err
	}
	lib, err := q.library(ctx, item)
	if err != nil {
		return err
	}
	n, err := RecordedBytes(lib, id, item.Media)
	if err != nil {
		return err
	}
	if n == 0 {
		return &Refusal{Text: "There is no recording to stop yet."}
	}
	dir, err := filing.PrepareStaging(lib, id, item.Media)
	if err != nil {
		return err
	}
	if err = seal(dir); err != nil {
		return err
	}
	q.mu.Lock()
	r := q.runs[id]
	q.mu.Unlock()
	if r != nil {
		r.stopCapture()
		return nil
	}
	if item.Media.Recording == nil {
		item.Media.Recording = &model.Recording{Site: siteKey(item.Media.Site)}
	}
	item.Media.Recording.Finish = true
	if err = q.Store.UpdateItemMedia(ctx, item.ID, item.Media); err != nil {
		return err
	}
	if err = q.Store.RetryJob(ctx, id); err != nil {
		return err
	}
	q.changed(ctx, id)
	q.Wake()
	return nil
}

// Recording reports whether the one live slot is in use.
func (q *Queue) Recording() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, r := range q.runs {
		if r.capture != nil {
			return true
		}
	}
	return false
}

// RecordedBytes also works before the first progress update after a crash.
func RecordedBytes(lib model.Library, id int64, m model.Media) (int64, error) {
	dir := filepath.Join(filing.StagingPath(lib, id, m), "tracks")
	tracks, err := loadFormats(dir)
	if err != nil || !tracks.Valid() {
		return 0, err
	}
	return tracks.Size(dir)
}

func loadFormats(dir string) (ytdlp.Tracks, error) {
	var tracks ytdlp.Tracks
	data, err := os.ReadFile(filepath.Join(dir, "formats"))
	if errors.Is(err, os.ErrNotExist) {
		// A missing formats file is normal before capture, but never assume
		// it means there is nothing to lose if the directory has tracks.
		entries, e := os.ReadDir(dir)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return tracks, e
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "media.f") {
				return tracks, errors.New("cannot identify the saved recording tracks")
			}
		}
		return tracks, nil
	}
	if err != nil {
		return tracks, err
	}
	if json.Unmarshal(data, &tracks) != nil || !tracks.Valid() {
		return tracks, errors.New("cannot read the saved recording formats")
	}
	return tracks, nil
}

func seal(dir string) error {
	file, err := os.OpenFile(filepath.Join(dir, "finish"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

// The tracks stay below staging, out of the list of files to publish.
// Filing removes them only after confirming the joined file in the library.
func (q *Queue) recordStream(r *run, lib model.Library) (err error) {
	m := &r.item.Media
	if m.Recording == nil {
		m.Recording = &model.Recording{Site: siteKey(m.Site)}
	}
	if m.LiveStatus == model.LiveUpcoming && m.Recording.Scheduled.IsZero() {
		m.Recording.Scheduled = m.StartsAt
	}
	// The finish marker outlives the run. A full disk after that point
	// belongs to the ordinary join policy, never to capture retries.
	joining := false
	defer func() {
		if err == nil || r.live != nil || r.ctx.Err() != nil {
			return
		}
		failure := explain(err)
		if m.Recording.Finish && failure.class == model.ErrDiskFull {
			return
		}
		if joining && !errors.Is(err, syscall.EIO) && !errors.Is(err, syscall.ESTALE) {
			return
		}
		p := q.schedule.decideLive(liveInput{event: localFailure, now: time.Now(), failure: failure, attempt: r.job.Attempt, recording: *m.Recording, recorded: m.Recording.HasParts})
		r.live = &p.verdict
		if *m.Recording != p.recording {
			*m.Recording = p.recording
			if e := q.Store.UpdateItemMedia(r.ctx, r.item.ID, *m); e != nil {
				err = e
			}
		}
	}()

	if err := filing.CheckLibrary(lib.Path); err != nil {
		return err
	}
	dir, err := filing.PrepareStaging(lib, r.job.ID, r.item.Media)
	if err != nil {
		return err
	}
	parts := filepath.Join(dir, "tracks")
	if err = os.Mkdir(parts, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if info, err := os.Lstat(parts); err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("cannot open the recording folder")
	}
	tracks, err := loadFormats(parts)
	if err != nil {
		return err
	}
	runner, release := q.runnerFor(r)
	defer release()
	if _, err = os.Stat(filepath.Join(dir, "finish")); errors.Is(err, os.ErrNotExist) {
		err = q.collectLive(r, lib, runner, parts, &tracks)
		if r.ctx.Err() == nil {
			if saveErr := q.Store.UpdateItemMedia(r.ctx, r.item.ID, r.item.Media); saveErr != nil {
				return saveErr
			}
		}
		if err != nil {
			return err
		}
		if err = r.ctx.Err(); err != nil {
			return err
		}
		if err = seal(dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if !m.Recording.Finish {
		m.Recording.Finish = true
		if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, *m); err != nil {
			return err
		}
	}
	// A failed reservation or a crash before the filing journal can leave
	// the checked output in place. Do not require room for another copy.
	joined := filepath.Join(dir, "media.mkv")
	if info, err := os.Lstat(joined); err == nil {
		if r.item.Media.LiveStatus == model.LiveWas && info.Mode().IsRegular() && info.Size() > 0 {
			return nil
		}
		return filing.ErrCollision
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	left, err := os.ReadDir(parts)
	if err != nil {
		return err
	}
	for _, entry := range left {
		if !strings.HasPrefix(entry.Name(), "join-") {
			continue
		}
		path := filepath.Join(parts, entry.Name())
		if info, e := entry.Info(); e == nil && info.Mode().IsRegular() {
			if err = os.Remove(path); err != nil {
				return err
			}
		}
	}
	size, err := tracks.Size(parts)
	if err != nil {
		return err
	}
	free, _, err := q.space(parts)
	if err != nil {
		return err
	}
	// The monitor stops with ten percent in hand for the final writes.
	if free < size {
		return &ytdlp.Error{Class: model.ErrDiskFull, Message: "Free enough space to join the recording. The parts are safe."}
	}
	joining = true
	r.meter.stage(StageMerge)
	q.Changes.Item(r.item.ID)
	duration, gap, err := runner.Join(r.ctx, parts, tracks)
	if err != nil {
		return err
	}
	_, missing := os.Lstat(filepath.Join(parts, "partial"))
	r.item.Media.Partial = gap || r.item.Media.Partial || !errors.Is(missing, os.ErrNotExist)
	r.item.Media.Duration, r.item.Media.LiveStatus = duration, model.LiveWas
	if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, r.item.Media); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	if pauses, e := q.Store.SitePauses(ctx); e == nil && pauses[siteKey(r.item.Media.Site)].IsZero() {
		_, _ = withCookies(ctx, q, r.item.Media.URL, func(cookies string) (struct{}, error) {
			return struct{}{}, runner.LiveSidecars(ctx, dir, r.item.Media, cookies)
		})
	}
	return os.Rename(filepath.Join(parts, "media.mkv"), joined)
}

// collectLive gathers the facts for decideLive and carries out its next step.
// A clean live exit needs another probe. Static DASH has a finite last piece.
func (q *Queue) collectLive(r *run, lib model.Library, runner ytdlp.Runner, dir string, tracks *ytdlp.Tracks) error {
	m := &r.item.Media
	profile, err := q.profile(r.ctx, r.job.ProfileID, lib)
	if err != nil {
		return err
	}
	req := ytdlp.Request{URL: m.URL, Dir: dir, Profile: profile}
	initial, err := tracks.Size(dir)
	if err != nil {
		return err
	}
	size := initial
	in := liveInput{event: beginLive, start: m.StartsAt, attempt: r.job.Attempt, runningSince: q.started}
	var fresh model.Media
	for {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		if r.capture.Err() != nil {
			in.event = stopLive
		}
		if size > 0 {
			m.Recording.HasParts = true
		}
		in.recording = *m.Recording
		in.now = time.Now()
		in.recorded, in.grew = size > 0, size > initial
		if in.recorded && (in.event == siteAnswer || in.event == captureEnded) {
			in.behind, err = tracks.Behind(dir, in.event == captureEnded && in.status == model.LivePost && in.failure.class == "")
			if err != nil {
				return err
			}
		}
		p := q.schedule.decideLive(in)
		*m.Recording = p.recording
		switch p.action {
		case sealPartial:
			m.Partial = true
			return nil
		case sealTracks:
			return nil
		case retryStream, askPerson, giveUp:
			if p.verdict.Class == model.ErrNotLiveYet {
				m.StartsAt = p.recording.Scheduled
			}
			r.live = &p.verdict
			return &ytdlp.Error{Class: p.verdict.Class, Message: p.verdict.Text, Raw: p.verdict.Detail}
		case askSite:
			in.rechecked = in.event == captureEnded
			fresh, err = withCookies(r.capture, q, m.URL, func(cookies string) (model.Media, error) {
				req.Cookies = cookies
				got, pair, e := runner.Live(r.capture, req, *m, *tracks)
				if e == nil {
					*tracks = pair
				}
				return got, e
			})
			in.event, in.status, in.usable = siteAnswer, fresh.LiveStatus, err == nil
			in.failure = failed{}
			if err == nil && fresh.LiveStatus == model.LiveNow {
				err = validStart(fresh)
				in.usable = err == nil
			}
			if err != nil {
				in.failure = explain(err)
				// A failed subprocess returned no status. Never reuse the item's
				// previous status as evidence about the current question.
				switch in.failure.class {
				case model.ErrNotLiveYet:
					in.status = model.LiveUpcoming
				case model.ErrUnsupported, model.ErrUnavailable:
				case model.ErrUnknown:
					if !goneStream.MatchString(in.failure.detail) {
						in.event = noAnswer
					}
				default:
					in.event = noAnswer
				}
			} else if !fresh.StartsAt.IsZero() {
				in.start = fresh.StartsAt
			}
		case takeTracks:
			if fresh.LiveStatus == model.LiveNow {
				fresh.Recording = m.Recording
				fresh.Partial = m.Partial || p.recording.Late
				*m = fresh
			}
			err = q.downloadLive(r, runner, req, fresh, *tracks, size)
			in.event, in.status, in.failure = captureEnded, fresh.LiveStatus, failed{}
			if err != nil {
				in.failure = explain(err)
				var engine *ytdlp.Error
				if !errors.As(err, &engine) && in.failure.class != model.ErrDiskFull {
					in.event = localFailure
				}
				tracks.Interrupted(dir, m.Recording)
			}
			size, err = tracks.Size(dir)
			if err != nil {
				return err
			}
		}
	}
}

func (q *Queue) downloadLive(r *run, runner ytdlp.Runner, req ytdlp.Request, fresh model.Media, tracks ytdlp.Tracks, size int64) error {
	dir := req.Dir
	m := &r.item.Media
	if err := q.liveProgress(r, dir, size, tracks); err != nil {
		return err
	}
	if size == 0 {
		if err := saveFormats(dir, tracks); err != nil {
			return err
		}
	} else {
		if err := tracks.Resume(dir); err != nil {
			return err
		}
		if fresh.LiveStatus == model.LiveNow && fresh.Extractor == "youtube" {
			skipped, err := runner.PassMissing(r.capture, dir, tracks, m.Recording)
			m.Partial = m.Partial || skipped
			if err != nil {
				return err
			}
		}
	}
	if err := q.Store.UpdateItemMedia(r.ctx, r.item.ID, *m); err != nil {
		return err
	}
	return q.captureTracks(r, runner, req, fresh, tracks)
}

var errInterrupted = &ytdlp.Error{Class: model.ErrNetwork, Message: "The recording stopped receiving pieces. dlish will try again."}

func saveFormats(dir string, tracks ytdlp.Tracks) error {
	tmp, err := os.CreateTemp(dir, "formats-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = json.NewEncoder(tmp).Encode(tracks)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "formats"))
}

// Disk checks must run even when the downloader is waiting for fragments.
func (q *Queue) captureTracks(r *run, runner ytdlp.Runner, req ytdlp.Request, fresh model.Media, tracks ytdlp.Tracks) error {
	dir := req.Dir
	until := r.item.Media.Recording.Until
	if until.IsZero() {
		until = time.Now().Add(liveLimit)
	}
	last, err := tracks.Sizes(dir)
	if err != nil {
		return err
	}
	grew := [2]time.Time{time.Now(), time.Now()}
	ctx, cancel := context.WithDeadline(r.capture, until)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.Capture(ctx, req, fresh, tracks) }()
	ticker := time.NewTicker(progressEvery)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			q.crashAt("captured")
			return err
		case now := <-ticker.C:
			sizes, err := tracks.Sizes(dir)
			size := sizes[0] + sizes[1]
			if err == nil {
				err = tracks.Backup(dir)
			}
			if err == nil {
				err = q.liveProgress(r, dir, size, tracks)
			}
			// Static DASH fetches one track at a time. Only the pair as
			// a whole can stall while finishing a post-live recording.
			if fresh.LiveStatus == model.LivePost && size > last[0]+last[1] {
				grew = [2]time.Time{now, now}
			}
			for i, n := range sizes {
				if n > last[i] {
					grew[i] = now
				}
				if err == nil && now.Sub(grew[i]) >= q.schedule.stall {
					err = errInterrupted
				}
			}
			last = sizes
			if err != nil {
				cancel()
				if stopped := <-done; stopped != nil && r.ctx.Err() != nil {
					return stopped
				}
				return err
			}
		}
	}
}

func (q *Queue) liveProgress(r *run, dir string, size int64, tracks ytdlp.Tracks) error {
	// Persist the first pieces before a pause or restart can put this
	// recording back among the queued jobs.
	if size > 0 && !r.item.Media.Recording.HasParts {
		r.item.Media.Recording.HasParts = true
		if err := q.Store.UpdateItemMedia(r.ctx, r.item.ID, r.item.Media); err != nil {
			return err
		}
	}
	free, _, err := q.space(dir)
	if err != nil {
		return err
	}
	if free < max(5_000_000_000, size+size/10) {
		return &ytdlp.Error{Class: model.ErrDiskFull, Message: "Free at least 5 GB and enough room to join the recording."}
	}
	age := time.Since(r.item.Media.StartsAt)
	recorded := tracks.Recorded(dir, age)
	r.meter.mu.Lock()
	r.meter.started = true
	r.meter.progress = Progress{Stage: "recording", Downloaded: size, Elapsed: recorded, LiveAge: age}
	r.meter.mu.Unlock()
	q.Changes.Item(r.item.ID)
	return nil
}
