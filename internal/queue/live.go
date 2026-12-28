package queue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
func (q *Queue) recordStream(r *run, lib model.Library) error {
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
	if info, err := os.Lstat(parts); err != nil || !info.IsDir() {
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

// collectLive is the only decision about the end of a capture. Even a
// successful downloader exit needs a fresh answer from the site.
func (q *Queue) collectLive(r *run, lib model.Library, runner ytdlp.Runner, dir string, tracks *ytdlp.Tracks) error {
	m := &r.item.Media
	if m.Recording == nil {
		m.Recording = &model.Recording{Site: siteKey(m.Site)}
	}
	rec := m.Recording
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
	captured := false
	for {
		if !rec.Until.IsZero() && time.Now().After(rec.Until) {
			if size == 0 {
				return &ytdlp.Error{Class: model.ErrUnavailable, Message: "The recording reached its time limit without receiving any video."}
			}
			return nil
		}
		if r.capture.Err() != nil {
			return r.ctx.Err()
		}
		fresh, probeErr := withCookies(r.capture, q, m.URL, func(cookies string) (model.Media, error) {
			req.Cookies = cookies
			got, pair, e := runner.Live(r.capture, req, *m, *tracks)
			if e == nil {
				*tracks = pair
			}
			return got, e
		})
		if r.capture.Err() != nil {
			return r.ctx.Err()
		}
		if probeErr != nil {
			if size > 0 && fresh.LiveStatus == model.LivePost {
				return nil
			}
			return r.waitLive(probeErr, size)
		}
		switch fresh.LiveStatus {
		case model.LiveNone, model.LiveWas:
			if size > 0 {
				return nil
			}
			return &ytdlp.Error{Class: model.ErrUnavailable, Message: "The stream ended before recording could start. Check for a replay."}
		case model.LiveUpcoming:
			if size > 0 {
				return r.waitLive(&ytdlp.Error{Class: model.ErrUnknown, Message: "The site says this recording has not started yet. dlish will check again."}, size)
			}
			if fresh.StartsAt.IsZero() {
				fresh.StartsAt = m.StartsAt
			}
			if !fresh.StartsAt.IsZero() && time.Since(fresh.StartsAt) > 72*time.Hour {
				return &ytdlp.Error{Class: model.ErrUnavailable, Message: "The stream still hasn't started three days after its scheduled time."}
			}
			fresh.Recording = rec
			*m = fresh
			return &ytdlp.Error{Class: model.ErrNotLiveYet, Message: "Waiting for the stream to start."}
		case model.LiveNow:
			if err = validStart(fresh); err != nil {
				return r.waitLive(err, size)
			}
			if rec.Until.IsZero() {
				rec.Until = fresh.StartsAt.Add(liveLimit)
				if fresh.StartsAt.After(time.Now()) {
					rec.Until = time.Now().Add(liveLimit)
				}
				if !rec.Until.After(time.Now()) {
					if size > 0 {
						return nil
					}
					// Admission already checked the age. Another stream may have
					// occupied the slot since then. Give this one a bounded turn.
					rec.Late = true
					rec.Until = time.Now().Add(liveLimit)
				}
			}
			rec.OddSince = time.Time{}
			fresh.Recording = rec
			fresh.Partial = m.Partial || rec.Late
			*m = fresh
			if captured {
				return r.waitLive(errInterrupted, size)
			}
		}
		if err = q.liveProgress(r, dir, size, *tracks); err != nil {
			if size > 0 && explain(err).class == model.ErrDiskFull {
				return nil
			}
			return err
		}
		if size == 0 {
			if err = saveFormats(dir, *tracks); err != nil {
				return err
			}
		} else {
			if err = tracks.Resume(dir); err != nil {
				return err
			}
			if fresh.LiveStatus == model.LiveNow && fresh.Extractor == "youtube" {
				skipped, e := runner.PassMissing(r.capture, dir, *tracks, rec)
				m.Partial = m.Partial || skipped
				if e != nil {
					return e
				}
			}
		}
		if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, *m); err != nil {
			return err
		}
		err = q.captureTracks(r, runner, req, fresh, *tracks)
		captured = true
		var statErr error
		size, statErr = tracks.Size(dir)
		if statErr != nil {
			return statErr
		}
		r.grew = size > initial
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		if fresh.LiveStatus == model.LivePost || r.capture.Err() != nil {
			return nil
		}
		if !rec.Until.IsZero() && time.Now().After(rec.Until) {
			continue
		}
		if err != nil {
			if size > 0 && explain(err).class == model.ErrDiskFull {
				return nil
			}
			tracks.Interrupted(dir, rec)
			return r.waitLive(err, size)
		}
	}
}

var errInterrupted = &ytdlp.Error{Class: model.ErrNetwork, Message: "The recording stopped receiving pieces. dlish will try again."}

func (r *run) waitLive(err error, size int64) error {
	class := explain(err).class
	if class == model.ErrNeedsLogin || class == model.ErrMembersOnly || class == model.ErrDiskFull {
		return err
	}
	if size == 0 && class == model.ErrUnsupported {
		return err
	}
	rec := r.item.Media.Recording
	if size > 0 && !errors.Is(err, errInterrupted) && class != model.ErrRateLimited {
		if rec.OddSince.IsZero() || r.grew {
			rec.OddSince = time.Now()
		}
		if time.Since(rec.OddSince) >= time.Hour && time.Since(r.item.Media.StartsAt) > time.Hour {
			r.item.Media.Partial = true
			return nil
		}
	}
	r.retryLive = true
	return err
}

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
