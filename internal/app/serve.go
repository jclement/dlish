package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/api"
	"github.com/jclement/dlish/internal/egress"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/indexer"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	// settingReady is set once the first libraries' folders exist. From then on a folder without its
	// marker means a disk that is not mounted, and must never be marked again.
	settingReady = "libraries_ready"
	// httpStopLimit is for requests under way. Downloads have their own, longer limit.
	httpStopLimit = 5 * time.Second
	// indexStopLimit is for the video whose chapters and subtitles are being read.
	indexStopLimit = 3 * time.Second
)

// Serve runs dlish until ctx ends, then stops it within 30 seconds, leaving downloads resumable.
// web is the built interface. ready, if not nil, is told the address once dlish answers.
func Serve(ctx context.Context, cfg Config, version string, web fs.FS, ready func(net.Addr)) error {
	return serveWith(ctx, cfg, version, web, ready, func(db *store.Store, tools playback.Tools) backgroundWork {
		return indexer.New(db, tools)
	})
}

// serveWith is Serve with the part that reads videos for the search, which tests replace.
func serveWith(ctx context.Context, cfg Config, version string, web fs.FS, ready func(net.Addr),
	newIndex func(*store.Store, playback.Tools) backgroundWork) error {
	programs, err := findTools()
	if err != nil {
		return err
	}
	if err := checkFolder(cfg.ConfigDir, "DLISH_CONFIG_DIR"); err != nil {
		return err
	}
	unlock, err := lock(cfg.ConfigDir)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	networks, err := api.AllowedNetworks(ctx, db)
	if err != nil {
		return err
	}
	allow, err := egress.ParseAllow(networks)
	if err != nil {
		return err
	}
	proxy, err := egress.Start(allow)
	if err != nil {
		return err
	}
	defer func() { _ = proxy.Close() }()

	versions, err := updater.Open(ctx, updater.Config{
		Dir: filepath.Join(cfg.ConfigDir, "yt-dlp"), FloorBin: programs.ytdlp, FFmpeg: programs.ffmpeg, ProxyURL: proxy.URL()})
	if err != nil {
		return fmt.Errorf("starting yt-dlp at %s: %w", programs.ytdlp, err)
	}
	jobs, err := queue.New(ctx, queue.Config{Store: db, Versions: versions, Runner: ytdlp.Runner{
		FFmpeg: programs.ffmpeg, ProxyURL: proxy.URL(), CacheDir: filepath.Join(cfg.ConfigDir, "cache")}})
	if err != nil {
		return err
	}
	tools := playback.Tools{FFmpeg: programs.ffmpeg, FFprobe: programs.ffprobe}
	server, err := api.New(api.Config{Store: db, Queue: jobs, Versions: versions, Proxy: proxy, Web: web,
		ConfigDir: cfg.ConfigDir, Player: tools, Version: version, SuppressAuth: cfg.SuppressAuth})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w. Set DLISH_ADDR to use another port", cfg.Addr, err)
	}
	if cfg.SuppressAuth {
		slog.Warn("SUPPRESS_AUTH is on: ANYONE WHO CAN REACH THIS ADDRESS IS SIGNED IN. Never use this outside development")
	}
	slog.Info("dlish is ready", "version", version, "address", listener.Addr().String(), "yt-dlp", versions.Status().Current)
	if ready != nil {
		ready(listener.Addr())
	}
	return run(ctx, jobs, server, newIndex(db, tools), listener)
}

// openStore opens the database and, on the first start only, creates the first libraries.
func openStore(ctx context.Context, cfg Config) (*store.Store, error) {
	db, err := store.Open(ctx, cfg.database(), cfg.MediaDir)
	if err != nil {
		return nil, err
	}
	if err := prepareLibraries(ctx, db, cfg); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func prepareLibraries(ctx context.Context, db *store.Store, cfg Config) error {
	if done, err := db.GetSetting(ctx, settingReady, "false"); err != nil || done == "true" {
		return err
	}
	if err := checkFolder(cfg.MediaDir, "DLISH_MEDIA_DIR"); err != nil {
		return err
	}
	libraries, err := db.ListLibraries(ctx)
	if err != nil {
		return err
	}
	for _, library := range libraries {
		if err := filing.InitLibrary(library.Path); err != nil {
			return fmt.Errorf("creating the library %s: %w", library.Name, err)
		}
	}
	return db.SetSetting(ctx, settingReady, "true")
}

// backgroundWork goes on until ctx ends, and may then take its time.
type backgroundWork interface{ Run(ctx context.Context) }

// run works until ctx ends or a part fails, then stops everything.
func run(ctx context.Context, jobs *queue.Queue, server *api.Server, index backgroundWork, listener net.Listener) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	web := &http.Server{
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout: it would cut event streams. Each request sets its own deadlines.
	}
	var parts sync.WaitGroup
	var jobsErr, webErr error
	parts.Go(func() {
		defer stop()
		jobsErr = jobs.Run(ctx)
	})
	parts.Go(func() { server.Run(ctx) })
	indexed := make(chan struct{})
	go func() { defer close(indexed); index.Run(ctx) }()
	parts.Go(func() {
		defer stop()
		if err := web.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			webErr = fmt.Errorf("serving HTTP: %w", err)
		}
	})
	<-ctx.Done()
	slog.Info("dlish is stopping. Downloads continue at the next start")
	limit, cancel := context.WithTimeout(context.Background(), httpStopLimit)
	defer cancel()
	if err := web.Shutdown(limit); err != nil {
		_ = web.Close()
	}
	parts.Wait()
	// Reading from a share that does not answer cannot be stopped. What it reads is saved whole or not at all.
	select {
	case <-indexed:
	case <-time.After(indexStopLimit):
		slog.Warn("stopping without the search, which waits for a disk")
	}
	return errors.Join(jobsErr, webErr)
}
