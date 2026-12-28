package ytdlp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// FragmentFD flushes the track before writing its position, but removes
// the position on success, even when its live generator just gave up.
// A copy one or more fragments behind repeats packets. Join drops those
// by decode time before muxing. Never round a position up.
func (t Tracks) Backup(dir string) error {
	for _, name := range t.names() {
		path := filepath.Join(dir, name+".ytdl")
		index, count := checkpoint(path)
		if index <= 0 {
			continue
		}
		if old, _ := checkpoint(path + ".saved"); old == index {
			continue
		}
		if err := savePosition(path+".saved", index, count); err != nil {
			return err
		}
	}
	return nil
}

func savePosition(path string, index, count int64) error {
	f, err := os.CreateTemp(filepath.Dir(path), "position-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = fmt.Fprintf(f, `{"downloader":{"current_fragment":{"index":%d},"fragment_count":%d}}`, index, count)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Resume undoes FragmentFD's final rename only after checking that the
// stream continues. A torn first checkpoint means replay from the start.
func (t Tracks) Resume(dir string) error {
	for _, name := range t.names() {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); err == nil {
			if _, err = os.Lstat(path + ".part"); !errors.Is(err, os.ErrNotExist) {
				return errors.New("both a finished and an unfinished recording track exist")
			}
			if err = os.Rename(path, path+".part"); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		info, err := os.Lstat(path + ".part")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			continue
		}
		if i, _ := checkpoint(path + ".ytdl"); i > 0 {
			continue
		}
		index, count := checkpoint(path + ".ytdl.saved")
		if err = savePosition(path+".ytdl", index, count); err != nil {
			return err
		}
	}
	return t.Backup(dir)
}

// Interrupted remembers which track, if either, repeatedly stopped at
// exactly the same fragment. A site outage alone never authorizes a skip.
func (t Tracks) Interrupted(dir string, rec *model.Recording) {
	for i, name := range t.names() {
		index, _ := checkpoint(filepath.Join(dir, name+".ytdl"))
		at := &rec.Stalled[i]
		if at.Index != index {
			*at = model.Fragment{Index: index, Since: time.Now()}
		}
		at.Tries++
	}
}

// PassMissing applies only to YouTube's live generator. Its zero-based
// sq is the number of completed fragments. Check the very next piece
// with the same fresh URL through dlish's proxy. Never skip the first.
func (r Runner) PassMissing(ctx context.Context, dir string, t Tracks, rec *model.Recording) (bool, error) {
	proxy, err := url.Parse(r.ProxyURL)
	if err != nil || proxy.Host == "" {
		return false, nil
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i, at := range rec.Stalled {
		if at.Index <= 0 || at.Tries < 3 || time.Since(at.Since) < 5*time.Minute {
			continue
		}
		path := filepath.Join(dir, t.names()[i]+".ytdl")
		index, count := checkpoint(path)
		if index != at.Index {
			continue
		}
		link, err := ParseURL(t.urls[i])
		if err != nil {
			continue
		}
		status := func(n int64) int {
			query := link.Query()
			query.Set("sq", strconv.FormatInt(n, 10))
			link.RawQuery = query.Encode()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.String(), nil)
			if err != nil {
				return 0
			}
			resp, err := client.Do(req)
			if err != nil {
				return 0
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode == http.StatusOK {
				if _, err = io.CopyN(io.Discard, resp.Body, 1); err != nil {
					return 0
				}
			}
			return resp.StatusCode
		}
		if code := status(index); (code == 404 || code == 410) && status(index+1) == 200 {
			// A crash between changing the checkpoint and saving the
			// item must not turn a known gap into an apparently whole film.
			marker, err := os.OpenFile(filepath.Join(dir, "partial"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				err = marker.Close()
			}
			if err != nil && !errors.Is(err, os.ErrExist) {
				return false, err
			}
			if err = savePosition(path, index+1, count); err != nil {
				return false, err
			}
			rec.Stalled[i] = model.Fragment{}
			return true, t.Backup(dir)
		}
	}
	return false, nil
}
