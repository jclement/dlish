package ytdlp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jclement/dlish/internal/model"
)

func TestSubtitlesArgs(t *testing.T) {
	runner := Runner{ProxyURL: testProxy}
	args, err := runner.subtitlesArgs(model.Profile{SubLangs: []string{"en", "pt-BR"}, AutoSubs: true,
		ExtraArgs: []string{"--sleep-requests", "1"}}, testLink)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--ignore-config", "--skip-download", "--write-subs --sub-langs en,pt-BR --convert-subs srt --write-auto-subs",
		"--playlist-items 1", "--sleep-requests=1"} {
		if !strings.Contains(joined, want) && !strings.Contains(joined, strings.ReplaceAll(want, "=", " ")) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	for _, guard := range guardArgs {
		if !slices.Contains(args, guard) {
			t.Errorf("missing the guard %q", guard)
		}
	}
	if !slices.Equal(args[len(args)-2:], []string{"--", testLink}) {
		t.Errorf("the link is not last: %q", args)
	}
	// It must not touch what is filed, nor take a refusal for a video without subtitles.
	for _, never := range []string{"--write-info-json", "--write-thumbnail", "--ignore-no-formats-error", "hunter2"} {
		if strings.Contains(joined, never) {
			t.Errorf("%q is in %q", never, joined)
		}
	}
	plain, err := runner.subtitlesArgs(model.Profile{SubLangs: []string{"en"}}, testLink)
	if err != nil || slices.Contains(plain, "--write-auto-subs") {
		t.Errorf("args %q, %v", plain, err)
	}
	for _, bad := range [][]string{nil, {"--exec"}, {"en,--exec"}, {"en fr"}} {
		if _, err := runner.subtitlesArgs(model.Profile{SubLangs: bad}, testLink); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestSubtitles(t *testing.T) {
	request := func(t *testing.T) Request {
		return Request{URL: testLink, Dir: t.TempDir(), Profile: model.Profile{SubLangs: []string{"en"}}}
	}
	t.Run("some", func(t *testing.T) {
		files, err := fakeRunner(t, "touch media.en.srt media.jpg media.en.vtt.part; ln -s /etc/passwd media.fr.srt").Subtitles(t.Context(), request(t))
		if err != nil || len(files) != 1 || filepath.Base(files[0].Path) != "media.en.srt" || files[0].Lang != "en" {
			t.Errorf("files %+v, %v", files, err)
		}
	})
	t.Run("none", func(t *testing.T) {
		files, err := fakeRunner(t, "echo '[info] There are no subtitles for the requested languages'").Subtitles(t.Context(), request(t))
		if err != nil || len(files) != 0 {
			t.Errorf("files %+v, %v", files, err)
		}
	})
	for name, test := range map[string]struct {
		script string
		class  model.ErrorClass
	}{
		"slowed down": {"echo 'ERROR: Unable to download video subtitles: HTTP Error 429: Too Many Requests' >&2; exit 1", model.ErrRateLimited},
		"withheld": {"echo 'WARNING: [youtube] x: There are missing subtitles languages because a PO token was not provided' >&2",
			model.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fakeRunner(t, test.script).Subtitles(t.Context(), request(t))
			_ = wantClass(t, err, test.class)
		})
	}
}
