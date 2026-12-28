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
		files, _, err := fakeRunner(t, "echo words > media.en.srt; touch media.de.srt media.jpg media.en.vtt.part; ln -s /etc/passwd media.fr.srt").Subtitles(t.Context(), request(t))
		if err != nil || len(files) != 1 || filepath.Base(files[0].Path) != "media.en.srt" || files[0].Lang != "en" {
			t.Errorf("files %+v, %v", files, err)
		}
	})
	t.Run("none", func(t *testing.T) {
		files, _, err := fakeRunner(t, "echo '[info] There are no subtitles for the requested languages'").Subtitles(t.Context(), request(t))
		if err != nil || len(files) != 0 {
			t.Errorf("files %+v, %v", files, err)
		}
	})
	const lost = "ERROR: Unable to download video subtitles for 'en': HTTP Error "
	for name, test := range map[string]struct {
		error string
		class model.ErrorClass
		only  bool
	}{
		"file refused":    {lost + "429: Too Many Requests", model.ErrRateLimited, true},
		"file missing":    {lost + "404: Not Found", model.ErrNetwork, true},
		"file forbidden":  {lost + "403: Forbidden", model.ErrNetwork, true},
		"video refused":   {"ERROR: [youtube] x: HTTP Error 429: Too Many Requests", model.ErrRateLimited, false},
		"video not there": {"ERROR: [youtube] x: Private video", model.ErrUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := fakeRunner(t, `echo "`+test.error+`" >&2; exit 1`).Subtitles(t.Context(), request(t))
			if failed := wantClass(t, err, test.class); failed.OnlySubtitles != test.only {
				t.Errorf("only the subtitles: %v", failed.OnlySubtitles)
			}
		})
	}
	t.Run("empty file", func(t *testing.T) {
		_, _, err := fakeRunner(t, "touch media.en.srt").Subtitles(t.Context(), request(t))
		_ = wantClass(t, err, model.ErrNetwork)
	})
}

// A run that ends well without a file means "none" only if yt-dlp says so and could read everything.
func TestNoSubtitlesOrNotRead(t *testing.T) {
	const missing = "WARNING: [youtube] x: There are missing subtitles languages because a PO token was not provided. "
	for warning, want := range map[string]struct {
		auto  bool
		class model.ErrorClass // empty: there are none
	}{
		"": {},
		"WARNING: [youtube] x: Unable to download JSON metadata: HTTP Error 429: Too Many Requests":             {class: model.ErrRateLimited},
		"WARNING: [youtube] x: Unable to download API page: The read operation timed out":                       {class: model.ErrNetwork},
		"WARNING: [youtube] x: Unable to download webpage: HTTP Error 404: Not Found":                           {class: model.ErrNetwork},
		"WARNING: [youtube] x: Unable to download webpage: The read operation timed out. Retrying (1/3)...":     {},
		"WARNING: [youtube] Unable to fetch GVS PO Token for web client: Missing required Visitor Data.":        {},
		"WARNING: [youtube] x: n challenge solving failed: Some formats may be missing.":                        {},
		missing + "Automatic captions for 1 languages are missing.":                                             {},
		missing + "Automatic captions for 2 languages are missing. ":                                            {auto: true, class: model.ErrUnknown},
		missing + "Subtitles for these languages are missing: de, fr.":                                          {auto: true},
		missing + "Subtitles for these languages are missing: de, en-GB. Automatic captions for 1 are missing.": {class: model.ErrUnknown},
	} {
		t.Run(warning, func(t *testing.T) {
			request := Request{URL: testLink, Dir: t.TempDir(), Profile: model.Profile{SubLangs: []string{"en.*"}, AutoSubs: want.auto}}
			files, _, err := fakeRunner(t, `echo "`+warning+`" >&2; echo "[info] `+noneListed+`"`).Subtitles(t.Context(), request)
			if want.class != "" {
				_ = wantClass(t, err, want.class)
			} else if err != nil || len(files) != 0 {
				t.Errorf("files %+v, %v", files, err)
			}
		})
	}
	_, _, err := fakeRunner(t, "true").Subtitles(t.Context(), Request{URL: testLink, Dir: t.TempDir(), Profile: model.Profile{SubLangs: []string{"en"}}})
	_ = wantClass(t, err, model.ErrUnknown)
}

// When only some came, it matters whether the site has no others or did not hand them over.
func TestSomeSubtitlesMissing(t *testing.T) {
	const list = "[info] x: Downloading subtitles: "
	for name, test := range map[string]struct {
		output, warning string
		none            []string
	}{
		"not listed": {list + "en", "", []string{"fr", "de.*"}},
		"empty":      {list + "en, fr", "", []string{"de.*"}},
		"a variant":  {list + "en, de-AT", "", []string{"fr"}},
		"held back": {list + "en", "WARNING: [youtube] x: There are missing subtitles languages because a PO token was not provided. " +
			"Subtitles for these languages are missing: fr.", []string{"de.*"}},
		"list not whole": {list + "en", "WARNING: [youtube] x: Unable to download API page: HTTP Error 429: Too Many Requests", nil},
		"no list":        {"", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			request := Request{URL: testLink, Dir: t.TempDir(), Profile: model.Profile{SubLangs: []string{"en", "fr", "de.*"}}}
			script := `echo words > media.en.srt; touch media.fr.srt; echo "` + test.output + `"; echo "` + test.warning + `" >&2`
			files, none, err := fakeRunner(t, script).Subtitles(t.Context(), request)
			if err != nil || len(files) != 1 || !slices.Equal(none, test.none) {
				t.Errorf("files %+v, none in %q, %v; want %q", files, none, err, test.none)
			}
		})
	}
}
