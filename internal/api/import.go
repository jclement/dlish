package api

import (
	"context"
	"crypto/rand"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/queue"
)

// The lock only protects memory. In particular a stalled directory read
// cannot hold up polling, stopping, or a scan of a different disk.
type importList struct {
	sync.Mutex
	jobs   map[string]*importJob
	closed bool
}

type importJob struct {
	ctx    context.Context
	status ImportStatus
	rows   []queue.ImportRow
	cancel context.CancelFunc
	active bool
	expiry *time.Timer
}

// Only idle previews and reports expire. A slow disk gets as long as it needs.
func (l *importList) expire(j *importJob) {
	j.expiry = time.AfterFunc(time.Hour, func() {
		l.Lock()
		defer l.Unlock()
		if !j.active {
			j.cancel()
			delete(l.jobs, j.status.ID)
		}
	})
}

func (l *importList) stop() {
	l.Lock()
	defer l.Unlock()
	l.closed = true
	for _, j := range l.jobs {
		if j.expiry != nil {
			j.expiry.Stop()
		}
		j.cancel()
	}
}

func (s *Server) scanImport(_ http.ResponseWriter, r *http.Request) (any, error) {
	req, err := decode[ImportScan](r)
	if err != nil {
		return nil, err
	}
	req.Site = strings.ToLower(strings.TrimSpace(req.Site))
	if !queue.ValidFolder(req.Folder) || !queue.ValidSite(req.Site) {
		return nil, invalid("Choose a relative folder without hidden names and enter a site such as youtube.")
	}
	lib, err := s.Store.GetLibrary(r.Context(), req.LibraryID)
	if err != nil {
		return nil, err
	}
	l := &s.imports
	l.Lock()
	defer l.Unlock()
	if l.closed || len(l.jobs) >= 2 {
		return nil, conflict("Close another import before starting one.")
	}
	if l.jobs == nil {
		l.jobs = map[string]*importJob{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	id := rand.Text()
	j := &importJob{ctx: ctx, status: ImportStatus{ID: id, Phase: "scanning", Entries: []ImportEntry{}}, cancel: cancel, active: true}
	l.jobs[id] = j
	go func() {
		rows, err := s.Queue.ScanImport(ctx, lib, req.Folder, req.Site, func(n int) { l.Lock(); j.status.Count = n; l.Unlock() })
		entries := make([]ImportEntry, len(rows))
		for i, row := range rows {
			m := row.Record.Media
			entry := ImportEntry{Path: row.Path, Title: m.Title, Site: m.Extractor, VideoID: m.ID, Source: row.Source, Problem: row.Problem, Replaces: []string{}, Sidecars: []string{}}
			for _, f := range row.Record.Replaces {
				entry.Replaces = append(entry.Replaces, f.Path)
			}
			for _, f := range row.Record.Files {
				if f.Kind != "media" {
					entry.Sidecars = append(entry.Sidecars, path.Base(f.Path))
				}
			}
			entries[i] = entry
		}
		l.Lock()
		defer l.Unlock()
		j.active = false
		if ctx.Err() != nil {
			delete(l.jobs, id)
			return
		}
		l.expire(j)
		j.rows = rows
		j.status.Entries = entries
		j.status.Phase = "ready"
		j.status.Count = len(rows)
		if err != nil {
			j.status.Phase = "done"
			j.status.Problem = queue.Sentence(err)
		}
	}()
	return j.status, nil
}

func (s *Server) getImport(_ http.ResponseWriter, r *http.Request) (any, error) {
	l := &s.imports
	l.Lock()
	defer l.Unlock()
	j := l.jobs[r.PathValue("id")]
	if j == nil {
		return nil, notFound("This import has ended. Scan again.")
	}
	result := j.status
	if j.active {
		result.Entries = []ImportEntry{}
	} else {
		result.Entries = slices.Clone(result.Entries)
	}
	return result, nil
}

func (s *Server) stopImport(_ http.ResponseWriter, r *http.Request) (any, error) {
	l := &s.imports
	l.Lock()
	defer l.Unlock()
	id := r.PathValue("id")
	if j := l.jobs[id]; j != nil {
		j.cancel()
		if !j.active {
			j.expiry.Stop()
			delete(l.jobs, id)
		}
	}
	return struct{}{}, nil
}

func (s *Server) saveImport(_ http.ResponseWriter, r *http.Request) (any, error) {
	choice, err := decode[ImportChoice](r)
	if err != nil {
		return nil, err
	}
	l := &s.imports
	l.Lock()
	defer l.Unlock()
	id := r.PathValue("id")
	j := l.jobs[id]
	if j == nil || j.status.Phase != "ready" {
		return nil, conflict("Scan again before importing.")
	}
	picked := map[int]bool{}
	for _, i := range choice.Rows {
		if i < 0 || i >= len(j.rows) || j.rows[i].Problem != "" || picked[i] {
			return nil, invalid("Choose only available entries from this scan.")
		}
		picked[i] = true
	}
	if len(picked) == 0 {
		return nil, invalid("Choose at least one entry.")
	}
	j.expiry.Stop()
	j.status.Phase = "saving"
	j.status.Count = 0
	j.status.Total = len(picked)
	j.active = true
	go func() {
		defer s.Queue.Changes.Reload()
		record := s.Queue.Importer(j.ctx, j.rows)
		for _, i := range choice.Rows {
			if j.ctx.Err() != nil {
				break
			}
			problem := record(j.rows[i])
			l.Lock()
			j.status.Count++
			j.status.Entries[i].Saved = problem == ""
			j.status.Entries[i].Problem = problem
			l.Unlock()
		}
		l.Lock()
		defer l.Unlock()
		j.active = false
		j.rows = nil
		j.status.Phase = "done"
		if j.ctx.Err() != nil {
			delete(l.jobs, id)
		} else {
			l.expire(j)
		}
	}()
	return struct{}{}, nil
}
