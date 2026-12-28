package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp/ytdlptest"
	"github.com/jclement/dlish/web"
)

func TestReadConfig(t *testing.T) {
	for name, test := range map[string]struct {
		env  map[string]string
		want string // part of the error; empty for none
	}{
		"defaults":                 {nil, ""},
		"bad address":              {map[string]string{"DLISH_ADDR": "8425"}, "DLISH_ADDR"},
		"sign-in off, everywhere":  {map[string]string{"SUPPRESS_AUTH": "true"}, "loopback"},
		"sign-in off, on a LAN":    {map[string]string{"SUPPRESS_AUTH": "true", "DLISH_ADDR": "192.0.2.1:8425"}, "loopback"},
		"sign-in off, by any name": {map[string]string{"SUPPRESS_AUTH": "true", "DLISH_ADDR": "localhost.evil.test:1"}, "loopback"},
		"sign-in off, loopback":    {map[string]string{"SUPPRESS_AUTH": "true", "DLISH_ADDR": "127.0.0.1:8425"}, ""},
		"sign-in off, IPv6":        {map[string]string{"SUPPRESS_AUTH": "1", "DLISH_ADDR": "[::1]:8425"}, ""},
		"sign-in unclear":          {map[string]string{"SUPPRESS_AUTH": "maybe"}, "SUPPRESS_AUTH"},
	} {
		cfg, err := ReadConfig(func(name string) string { return test.env[name] })
		if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
		if test.env == nil && cfg != (Config{Addr: ":8425", ConfigDir: "/config", MediaDir: "/media"}) {
			t.Errorf("defaults: %+v", cfg)
		}
	}
}

// programs puts stand-ins on PATH, leaving out those named.
func programs(t *testing.T, without ...string) {
	t.Helper()
	bin := filepath.Dir(ytdlptest.New(t).Bin("2026.01.01"))
	for _, name := range []string{"ffmpeg", "ffprobe", "deno"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range without {
		if err := os.Remove(filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
}

func testConfig(t *testing.T) Config {
	return Config{Addr: "127.0.0.1:0", ConfigDir: filepath.Join(t.TempDir(), "config"), MediaDir: filepath.Join(t.TempDir(), "media")}
}

// serve runs dlish and returns its address and a function that stops it.
func serve(t *testing.T, cfg Config) (address string, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready, done := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		done <- Serve(ctx, cfg, "test", web.Files(), func(address net.Addr) { ready <- address })
	}()
	select {
	case address := <-ready:
		return "http://" + address.String(), func() error { cancel(); return <-done }
	case err := <-done:
		t.Fatalf("dlish did not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("dlish did not start in time")
	}
	return "", nil
}

func TestServe(t *testing.T) {
	programs(t)
	cfg := testConfig(t)
	address, stop := serve(t, cfg)
	response, err := http.Get(address + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if string(content) != `{"data":{"status":"ok","version":"test"}}` {
		t.Errorf("health: %s", content)
	}
	if err := Serve(t.Context(), cfg, "test", web.Files(), nil); err == nil || !strings.Contains(err.Error(), "another dlish") {
		t.Errorf("a second dlish: %v", err)
	}
	if err := stop(); err != nil {
		t.Errorf("stopping: %v", err)
	}

	// An unmounted disk leaves an empty folder. Starting again must not mark it as the library.
	markers, err := filepath.Glob(filepath.Join(cfg.MediaDir, "*", filing.MarkerName))
	if err != nil || len(markers) == 0 {
		t.Fatalf("the first start made no libraries: %v", err)
	}
	if err := os.Remove(markers[0]); err != nil {
		t.Fatal(err)
	}
	_, stop = serve(t, cfg)
	if err := stop(); err != nil {
		t.Errorf("stopping: %v", err)
	}
	if _, err := os.Stat(markers[0]); !os.IsNotExist(err) {
		t.Errorf("a later start marked a folder again: %v", err)
	}
}

func TestStartupChecks(t *testing.T) {
	for _, name := range []string{"ffmpeg", "ffprobe", "yt-dlp"} {
		programs(t, name)
		if err := Serve(t.Context(), testConfig(t), "test", web.Files(), nil); err == nil || !strings.HasPrefix(err.Error(), name+" was not found") {
			t.Errorf("without %s: %v", name, err)
		}
	}
	programs(t, "deno")
	if _, err := findTools(); err != nil {
		t.Errorf("a missing JavaScript runtime is only a warning: %v", err)
	}
	if os.Getuid() == 0 {
		return // root can write anywhere
	}
	cfg := testConfig(t)
	if err := os.MkdirAll(cfg.MediaDir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := Serve(t.Context(), cfg, "test", web.Files(), nil); err == nil || !strings.Contains(err.Error(), cfg.MediaDir) || !strings.Contains(err.Error(), "DLISH_MEDIA_DIR") {
		t.Errorf("a media folder that cannot be written: %v", err)
	}
}

func TestResetPassword(t *testing.T) {
	cfg := testConfig(t)
	reset := func(input string) (string, error) {
		var out strings.Builder
		err := ResetPassword(t.Context(), cfg, strings.NewReader(input), &out)
		return out.String(), err
	}
	if _, err := reset("x\n"); err == nil || !strings.Contains(err.Error(), "DLISH_CONFIG_DIR") {
		t.Errorf("without a database: %v", err)
	}
	if err := os.MkdirAll(cfg.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), cfg.database(), cfg.MediaDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }() // open meanwhile, as with a running dlish
	if _, err := reset("long enough\n"); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Errorf("without an account: %v", err)
	}
	if err := db.CreateAccount(t.Context(), "sam", "forgotten password"); err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reset("short\n"); err == nil {
		t.Error("a short password was taken")
	}
	if out, err := reset("a new password\r\n"); err != nil || strings.Contains(out, "a new password") {
		t.Errorf("chosen: %q, %v", out, err)
	}
	if db.CheckLogin(t.Context(), "sam", "a new password") != nil || db.CheckSession(t.Context(), token) == nil {
		t.Error("the new password does not work, or an old session still does")
	}
	out, err := reset("")
	_, made, found := strings.Cut(strings.TrimSpace(out), "The new password is: ")
	if err != nil || !found || db.CheckLogin(t.Context(), "sam", made) != nil {
		t.Errorf("made up: %q, %v", out, err)
	}
}

type stuck struct{ never chan struct{} }

func (s stuck) Run(context.Context) { <-s.never }

// A network share that does not answer holds whoever reads from it, but not dlish.
func TestStoppingWhileADiskHangs(t *testing.T) {
	programs(t)
	cfg := testConfig(t)
	disk := stuck{make(chan struct{})}
	t.Cleanup(func() { close(disk.never) })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- serveWith(ctx, cfg, "test", web.Files(), func(net.Addr) { stop() },
			func(*store.Store, playback.Tools) backgroundWork { return disk })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("dlish waits for the disk")
	}
}
