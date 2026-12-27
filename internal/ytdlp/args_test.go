package ytdlp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jclement/dlish/internal/model"
)

func TestParseURL(t *testing.T) {
	for raw, want := range map[string]error{
		"https://example.test/watch?v=1":   nil,
		"  http://example.test:8080/a ":    nil,
		"HTTPS://Example.test/":            nil,
		"":                                 ErrBadURL,
		"example.test/watch":               ErrBadURL,
		"--exec=id":                        ErrBadURL,
		"file:///etc/passwd":               ErrBadURL,
		"ftp://example.test/a":             ErrBadURL,
		"ytsearch:cats":                    ErrBadURL,
		"https://":                         ErrBadURL,
		"https://:80/":                     ErrBadURL,
		"https://a.test/\n--exec":          ErrBadURL,
		"https://user:secret@example.test": ErrURLHasPassword,
		"https://a.test/#__youtubedl_smuggle=%7B%7D": ErrBadURL,
	} {
		if _, err := ParseURL(raw); !errors.Is(err, want) {
			t.Errorf("ParseURL(%q) = %v, want %v", raw, err, want)
		}
	}
	if _, err := ParseURL("https://user:hunter2@bad host/"); strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the error repeats the password: %v", err)
	}
}

func TestNormalizeExtraArgs(t *testing.T) {
	accepted := []string{
		"--format-sort=vcodec:h264,+size,fps~30",
		"--limit-rate=4.5M",
		"--sleep-requests=0.75",
		"--concurrent-fragments=16",
		"--impersonate=chrome-131:windows-10",
		"--extractor-args=youtube:player_client=web,default;skip=dash",
	}
	for _, arg := range accepted {
		if got, err := NormalizeExtraArgs([]string{arg}); err != nil || !slices.Equal(got, []string{arg}) {
			t.Errorf("%q: got %v, %v", arg, got, err)
		}
	}
	got, err := NormalizeExtraArgs([]string{"--limit-rate", "5M", "--impersonate=chrome"})
	if err != nil || !slices.Equal(got, []string{"--limit-rate=5M", "--impersonate=chrome"}) {
		t.Errorf("split form: got %v, %v", got, err)
	}

	for _, args := range [][]string{
		{"--exec=id"}, {"--netrc-cmd=id"}, {"--netrc-c=id"}, {"--proxy="}, {"--cookies-from-browser=chrome"},
		{"--plugin-dirs=."}, {"--config-locations=-"}, {"--enable-file-urls"}, {"--downloader=aria2c"},
		{"--limit-r=5M"}, {"--limit-rat"}, {"-r5M"}, {"-S", "res"}, {"--LIMIT-RATE=5M"}, // abbreviations and aliases
		{"--limit-rate"}, {"--limit-rate="}, {"--limit-rate", "--exec=id"}, {"--limit-rate=5M --exec"},
		{"--limit-rate=5M\n--exec=id"}, {"--concurrent-fragments=0"}, {"--concurrent-fragments=17"},
		{"--sleep-requests=61"}, {"--sleep-requests=nan"}, {"--sleep-requests=-1"},
		{"--extractor-args=youtube:po_token=x"}, {"--extractor-args=generic:hls_key=http://10.0.0.1"},
		{"--extractor-args=unknown:skip=a"}, {"--extractor-args=youtube"}, {"--extractor-args=youtube:skip=a;x=b"},
		{"https://example.test"}, {""}, {"--"},
	} {
		if got, err := NormalizeExtraArgs(args); err == nil {
			t.Errorf("%q was accepted as %q", args, got)
		}
	}
}

func TestDownloadArgs(t *testing.T) {
	runner := Runner{ProxyURL: "http://dlish:hunter2@127.0.0.1:1", FFmpeg: "/opt/ffmpeg"}
	args, err := runner.downloadArgs(model.Profile{
		MaxHeight: 1080, SubLangs: []string{"en", "pt-BR", "de.*"}, AutoSubs: true, SponsorBlock: true,
		ExtraArgs: []string{"--format-sort=vcodec:h264"},
	}, "https://example.test/v")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args[len(args)-2:], []string{"--", "https://example.test/v"}) {
		t.Errorf("the link is not last, after --: %q", args)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--ignore-config", "--no-plugin-dirs", "--config-locations -", "--output media.%(ext)s",
		"--sub-langs en,pt-BR,de.*", "--write-auto-subs", "--sponsorblock-mark", "--ffmpeg-location /opt/ffmpeg",
		"--no-cache-dir", "--remux-video mkv", "--embed-chapters", "--write-info-json",
		"--break-match-filters !is_live", "--downloader rtmp:ffmpeg", "--downloader m3u8:native",
		"--downloader-args ffmpeg_i:-protocol_whitelist http,tcp,crypto,data -format_whitelist hls,mpegts,mov,matroska,aac,mp3,ac3,eac3,webvtt",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	if filters, guarded := strings.Count(joined, "[protocol~="), strings.Count(joined, "[url~='^https?://']"); guarded != filters {
		t.Errorf("%d of %d format filters check the address", guarded, filters)
	}
	if strings.Contains(joined, "hunter2") {
		t.Error("the proxy credential is visible in the arguments")
	}
	// The last --format-sort wins in yt-dlp, and the height limit must win.
	if strings.Index(joined, "res:1080") < strings.Index(joined, "vcodec:h264") {
		t.Error("an extra argument outranks the height limit")
	}

	audio, err := runner.downloadArgs(model.Profile{AudioOnly: true, MaxHeight: 720}, "https://example.test/v")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(audio, "--no-embed-info-json") {
		t.Error("the info.json, with its cookies, may end up inside the audio file")
	}
	if !slices.Contains(audio, "--extract-audio") || slices.Contains(audio, "--remux-video") {
		t.Errorf("audio arguments: %q", audio)
	}
}

func TestValidateProfile(t *testing.T) {
	if err := ValidateProfile(model.Profile{}); err != nil {
		t.Errorf("the default profile is invalid: %v", err)
	}
	for _, profile := range []model.Profile{
		{MaxHeight: -1},
		{SubLangs: []string{"-en"}}, {SubLangs: []string{"en,fr"}}, {SubLangs: []string{""}}, {SubLangs: []string{".*"}},
		{ExtraArgs: []string{"--exec=id"}},
	} {
		if err := ValidateProfile(profile); err == nil {
			t.Errorf("%+v was accepted", profile)
		}
	}
}
