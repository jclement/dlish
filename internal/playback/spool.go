// A place for output that is made faster than someone takes it.
package playback

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

// spool is a file that one goroutine writes while another reads what is there already. So a program can
// finish at its own speed, however slow the reader is. The file has no name, and is gone once closed.
type spool struct {
	file *os.File

	mu      sync.Mutex
	written int64
	err     error         // io.EOF once all is written
	changed chan struct{} // closed when more is written, or nothing more will be
}

func newSpool(dir string) (*spool, error) {
	file, err := os.CreateTemp(dir, "piece-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &spool{file: file, changed: make(chan struct{})}, nil
}

func (s *spool) Write(content []byte) (int, error) {
	n, err := s.file.Write(content)
	s.announce(int64(n), nil)
	return n, err
}

// finish says that no more comes, because of err or because that was all.
func (s *spool) finish(err error) {
	if err == nil {
		err = io.EOF
	}
	s.announce(0, err)
}

func (s *spool) announce(more int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written += more
	s.err = err
	close(s.changed)
	s.changed = make(chan struct{})
}

// copyTo sends everything to the reader as it comes, and returns why the writer finished.
func (s *spool) copyTo(ctx context.Context, to io.Writer) error {
	for sent := int64(0); ; {
		s.mu.Lock()
		written, err, changed := s.written, s.err, s.changed
		s.mu.Unlock()
		if sent < written {
			n, err := io.Copy(to, io.NewSectionReader(s.file, sent, written-sent))
			if err != nil {
				return err
			}
			sent += n
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
