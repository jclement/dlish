package updater

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/ytdlp"
)

// canaryClip is one second of a test pattern, made with ffmpeg for this purpose.
//
//go:embed canary.mp4
var canaryClip []byte

const canaryTimeout = 3 * time.Minute

// tryOut decides whether an installation is fit to use: it starts and is the version it claims to
// be, it can download and convert a clip without the internet, and it can read a public page.
//
// The version check matters beyond compatibility. The signature covers the files but not the
// release name, so an old signed release offered under a new name is caught here.
func (u *Updater) tryOut(ctx context.Context, bin, version string) error {
	ctx, cancel := context.WithTimeout(ctx, canaryTimeout)
	defer cancel()
	runner := ytdlp.Runner{Bin: bin, FFmpeg: u.cfg.FFmpeg, ProxyURL: u.cfg.ProxyURL}

	reported, err := runner.Version(ctx)
	if err != nil {
		return fmt.Errorf("it does not start: %w", err)
	}
	if reported != version {
		return fmt.Errorf("it says it is version %s, not %s", reported, version)
	}
	if err := downloadClip(ctx, runner); err != nil {
		return fmt.Errorf("it could not download the test clip: %w", err)
	}
	if _, err := runner.Probe(ctx, u.cfg.ProbeURL); err != nil {
		return &pageError{fmt.Errorf("it could not read %s: %w", u.cfg.ProbeURL, err)}
	}
	return nil
}

// pageError is a failure of the last test alone: the public page.
type pageError struct{ cause error }

func (e *pageError) Error() string { return e.cause.Error() }
func (e *pageError) Unwrap() error { return e.cause }

// sameOutsideCause reports whether two trials failed on the public page only, both for a reason that
// is this machine's connection and not yt-dlp: the site takes it for a bot, or it cannot be reached.
func sameOutsideCause(one, other error) bool {
	return bothOnPage(one, other, ytdlp.IsBotCheck) || bothOnPage(one, other, hasClass(model.ErrNetwork))
}

// bothLimited reports whether the public page refused both trials for asking too often.
func bothLimited(one, other error) bool {
	return bothOnPage(one, other, hasClass(model.ErrRateLimited))
}

func bothOnPage(one, other error, matches func(error) bool) bool {
	var page *pageError
	return errors.As(one, &page) && errors.As(other, &page) && matches(one) && matches(other)
}

func hasClass(class model.ErrorClass) func(error) bool {
	return func(err error) bool {
		var failed *ytdlp.Error
		return errors.As(err, &failed) && failed.Class == class
	}
}

// downloadClip runs a whole download against a server on loopback. The egress proxy would refuse
// loopback, so the server plays the part of the proxy and answers for a host that does not exist.
func downloadClip(ctx context.Context, runner ytdlp.Runner) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(canaryClip))
		}),
	}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	dir, err := os.MkdirTemp("", "dlish-canary-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	runner.ProxyURL = "http://" + listener.Addr().String()
	result, err := runner.Download(ctx, ytdlp.Request{
		URL: "http://canary.invalid/clip.mp4", Dir: dir, Profile: model.Profile{},
	}, nil)
	if err != nil {
		return err
	}
	for _, file := range result.Files {
		if file.Role != ytdlp.RoleMedia {
			continue
		}
		if stat, err := os.Stat(file.Path); err != nil || stat.Size() == 0 {
			return errors.New("the clip came out empty")
		}
	}
	return nil
}
