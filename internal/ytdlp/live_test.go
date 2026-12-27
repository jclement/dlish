//go:build live

package ytdlp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/egress"
	"github.com/jclement/dlish/internal/model"
)

// These need the internet, yt-dlp and ffmpeg. Run them by hand and sparingly:
//
//	go test -tags live -run Live -v ./internal/ytdlp
//
// Both films are published under a Creative Commons licence.
const (
	liveTrailer = "https://commons.wikimedia.org/wiki/File:Big_Buck_Bunny_Trailer_400p.ogv"
	liveFilm    = "https://www.youtube.com/watch?v=aqz-KE-bpKQ"
)

func liveRunner(t *testing.T) (Runner, context.Context) {
	t.Helper()
	proxy, err := egress.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	return Runner{Bin: "yt-dlp", ProxyURL: proxy.URL()}, ctx
}

func TestLiveProbeAndDownload(t *testing.T) {
	t.Parallel()
	runner, ctx := liveRunner(t)
	probe, err := runner.Probe(ctx, liveTrailer)
	if err != nil || probe.Media == nil {
		t.Fatalf("probe: %+v, %v", probe, err)
	}
	t.Logf("%+v", *probe.Media)

	dir, updates := t.TempDir(), 0
	result, err := runner.Download(ctx, Request{URL: liveTrailer, Dir: dir}, func(model.Progress) { updates++ })
	if err != nil {
		t.Fatal(err)
	}
	roles := map[Role]int{}
	for _, file := range result.Files {
		stat, err := os.Stat(file.Path)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s %s, %d bytes", file.Role, filepath.Base(file.Path), stat.Size())
		roles[file.Role]++
	}
	if roles[RoleMedia] != 1 || roles[RoleInfo] != 1 || updates == 0 {
		t.Errorf("roles %v, %d progress updates", roles, updates)
	}
}

func TestLiveYouTubeProbe(t *testing.T) {
	t.Parallel()
	runner, ctx := liveRunner(t)
	probe, err := runner.Probe(ctx, liveFilm)
	if err != nil || probe.Media == nil {
		t.Fatalf("probe: %+v, %v", probe, err)
	}
	media := probe.Media
	if media.Extractor != "youtube" || media.Site != "youtube.com" || media.ID != "aqz-KE-bpKQ" ||
		media.Duration < 10*time.Minute || media.PublishedAt.IsZero() || media.SizeBytes == 0 {
		t.Errorf("%+v", *media)
	}
}

// The real yt-dlp must report a refusal in words that classify recognises, whichever of its
// network libraries made the request.
func TestLiveRefusalIsBlocked(t *testing.T) {
	t.Parallel()
	runner, ctx := liveRunner(t)
	for _, link := range []string{"http://127.0.0.1:9/a.mp4", "https://127.0.0.1:9/a.mp4", "http://169.254.169.254/latest/meta-data"} {
		_, err := runner.Probe(ctx, link)
		_ = wantClass(t, err, model.ErrBlocked)
	}
}
