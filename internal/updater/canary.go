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
		return fmt.Errorf("it could not read %s: %w", u.cfg.ProbeURL, err)
	}
	return nil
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
