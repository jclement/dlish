package queue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const liveLimit = 12 * time.Hour

func checkStart(m model.Media) error {
	if m.StartsAt.IsZero() {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "The site didn't say when this stream started. dlish can't record it."}
	}
	if m.StartsAt.After(time.Now().Add(time.Minute)) {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "The site gave a start time in the future for a stream that is already live."}
	}
	if time.Since(m.StartsAt) >= liveLimit {
		return &ytdlp.Error{Class: model.ErrUnsupported, Message: "This stream has already run for 12 hours. dlish records only the first 12 hours."}
	}
	return nil
}

// StopAndKeep ends only capture. The worker keeps its lease and finishes
// normally, even if the container restarts just after the stop.
func (q *Queue) StopAndKeep(ctx context.Context, id int64) error {
	q.control.Lock()
	defer q.control.Unlock()
	q.mu.Lock()
	r := q.runs[id]
	q.mu.Unlock()
	if r == nil || r.capture == nil {
		return store.ErrNotFound
	}
	if p, ok := r.meter.read(); !ok || p.Stage != "recording" || p.Downloaded == 0 {
		return &Refusal{Text: "There is no recording to stop yet."}
	}
	item, err := q.Store.GetItem(ctx, r.job.ItemID)
	if err != nil {
		return err
	}
	library, err := q.library(ctx, item)
	if err != nil {
		return err
	}
	dir, err := filing.PrepareStaging(library, id, item.Media)
	if err != nil {
		return err
	}
	if err = seal(dir); err != nil {
		return err
	}
	r.stopCapture()
	return nil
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
	var tracks ytdlp.Tracks
	data, err := os.ReadFile(filepath.Join(parts, "formats"))
	if err == nil {
		if err = json.Unmarshal(data, &tracks); err != nil || !tracks.Valid() {
			return errors.New("cannot read the saved recording formats")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	runner, release := q.runnerFor(r)
	defer release()
	if _, err = os.Stat(filepath.Join(dir, "finish")); errors.Is(err, os.ErrNotExist) {
		if err = q.collectLive(r, lib, runner, parts, &tracks); err != nil {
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
	r.item.Media.Partial, r.item.Media.Duration, r.item.Media.LiveStatus = gap, duration, model.LiveWas
	if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, r.item.Media); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	_, _ = withCookies(ctx, q, r.item.Media.URL, func(cookies string) (struct{}, error) {
		return struct{}{}, runner.LiveSidecars(ctx, dir, r.item.Media, cookies)
	})
	return os.Rename(filepath.Join(parts, "media.mkv"), joined)
}

func (q *Queue) collectLive(r *run, lib model.Library, runner ytdlp.Runner, dir string, tracks *ytdlp.Tracks) error {
	media := r.item.Media
	profile, err := q.profile(r.ctx, r.job.ProfileID, lib)
	if err != nil {
		return err
	}
	req := ytdlp.Request{URL: media.URL, Dir: dir, Profile: profile}
	size, err := tracks.Size(dir)
	if err != nil {
		return err
	}
	if size > 0 && (!tracks.Resumable(dir) || checkStart(media) != nil) {
		return nil
	}
	fresh, err := withCookies(r.capture, q, media.URL, func(cookies string) (model.Media, error) {
		req.Cookies = cookies
		got, pair, err := runner.Live(r.capture, req, media, *tracks)
		if err == nil {
			*tracks = pair
		}
		return got, err
	})
	if err != nil {
		if size > 0 && (explain(err).class == model.ErrUnsupported || explain(err).class == model.ErrUnavailable || r.capture.Err() != nil) {
			return nil
		}
		return err
	}
	if fresh.LiveStatus == model.LiveUpcoming {
		if size > 0 {
			return nil
		}
		r.item.Media = fresh
		if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, fresh); err != nil {
			return err
		}
		return &ytdlp.Error{Class: model.ErrNotLiveYet, Message: "Waiting for the stream to start."}
	}
	if fresh.LiveStatus == model.LiveNow {
		if err = checkStart(fresh); err != nil {
			if size > 0 {
				return nil
			}
			return err
		}
		r.item.Media = fresh
		if err = q.Store.UpdateItemMedia(r.ctx, r.item.ID, fresh); err != nil {
			return err
		}
	}
	if size == 0 {
		data, err := json.Marshal(tracks)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp(dir, "formats-")
		if err != nil {
			return err
		}
		if _, err = tmp.Write(data); err != nil {
			_ = tmp.Close()
			return err
		}
		if err = tmp.Close(); err != nil {
			return err
		}
		if err = os.Rename(tmp.Name(), filepath.Join(dir, "formats")); err != nil {
			return err
		}
	}
	if err = q.liveProgress(r, dir, size, *tracks); err != nil {
		if size > 0 && explain(err).class == model.ErrDiskFull {
			return nil
		}
		return err
	}
	return q.captureTracks(r, runner, req, fresh, *tracks)
}

// Disk checks must run even when the downloader is waiting for fragments.
func (q *Queue) captureTracks(r *run, runner ytdlp.Runner, req ytdlp.Request, fresh model.Media, tracks ytdlp.Tracks) error {
	dir := req.Dir
	until := r.item.Media.StartsAt.Add(liveLimit)
	if remaining := time.Until(until); remaining > liveLimit {
		until = time.Now().Add(liveLimit)
	}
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
			if ctx.Err() != nil || fresh.LiveStatus == model.LivePost {
				return nil
			}
			if err != nil && explain(err).class == model.ErrDiskFull {
				if n, _ := tracks.Size(dir); n > 0 {
					return nil
				}
			}
			return err
		case <-ticker.C:
			size, err := tracks.Size(dir)
			if err == nil {
				err = q.liveProgress(r, dir, size, tracks)
			}
			if err != nil {
				cancel()
				if stopped := <-done; stopped != nil && r.ctx.Err() != nil {
					return stopped
				}
				if size > 0 && explain(err).class == model.ErrDiskFull {
					return nil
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
