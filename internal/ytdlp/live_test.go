//go:build live

package ytdlp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

// Stops a download part-way, then resumes it in the same folder. The film comes as separate video
// and audio, so this also covers merging, the thumbnail and sponsor marks.
func TestLiveCancelResumeAndMerge(t *testing.T) {
	t.Parallel()
	runner, ctx := liveRunner(t)
	request := Request{URL: liveFilm, Dir: t.TempDir(), Profile: model.Profile{
		MaxHeight: 144, SponsorBlock: true, ExtraArgs: []string{"--limit-rate=2M"},
	}}
	first, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err := runner.Download(first, request, func(p model.Progress) {
		if p.Downloaded > 2<<20 {
			cancel()
		}
	})
	_ = wantClass(t, err, model.ErrCancelled)
	partial, _ := filepath.Glob(filepath.Join(request.Dir, "*.part"))
	if len(partial) == 0 {
		t.Fatal("no partial file was kept")
	}

	request.Profile.ExtraArgs = nil
	resumedAt, merged := int64(0), false
	result, err := runner.Download(ctx, request, func(p model.Progress) {
		if resumedAt == 0 {
			resumedAt = p.Downloaded
		}
		merged = merged || p.Stage == "merge"
	})
	if err != nil {
		t.Fatal(err)
	}
	if resumedAt < 1<<20 || !merged {
		t.Errorf("resumed at byte %d, merged %v", resumedAt, merged)
	}
	wantLiveRoles(t, result, RoleMedia, RoleInfo, RoleThumbnail)
	streams, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type,height",
		"-of", "csv=p=0", mediaPath(result)).Output()
	if err != nil || !strings.Contains(string(streams), "video,144") || !strings.Contains(string(streams), "audio") {
		t.Errorf("streams %q, %v", streams, err)
	}
}

func TestLiveAudioOnly(t *testing.T) {
	t.Parallel()
	runner, ctx := liveRunner(t)
	result, err := runner.Download(ctx, Request{URL: liveTrailer, Dir: t.TempDir(), Profile: model.Profile{AudioOnly: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantLiveRoles(t, result, RoleMedia, RoleInfo)
	if extension := filepath.Ext(mediaPath(result)); !slices.Contains(audioExtensions, extension) {
		t.Errorf("got a %s file, want audio", extension)
	}
}

func wantLiveRoles(t *testing.T, result Result, roles ...Role) {
	t.Helper()
	for _, role := range roles {
		if !slices.ContainsFunc(result.Files, func(file File) bool { return file.Role == role }) {
			t.Errorf("no %s in %+v", role, result.Files)
		}
	}
}

func mediaPath(result Result) string {
	for _, file := range result.Files {
		if file.Role == RoleMedia {
			return file.Path
		}
	}
	return ""
}
