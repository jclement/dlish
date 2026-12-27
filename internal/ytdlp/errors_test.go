package ytdlp

import (
	"strings"
	"testing"

	"github.com/jclement/dlish/internal/egress"
	"github.com/jclement/dlish/internal/model"
)

const reportHint = "; please report this issue on  https://github.com/yt-dlp/yt-dlp/issues?q= , filling out the appropriate issue template. Confirm you are on the latest version using  yt-dlp -U"

// Each case is wording yt-dlp prints. "row" is a piece of the pattern the case is there to cover.
var failureCases = []struct {
	class  model.ErrorClass
	stderr string
}{
	{model.ErrBlocked, "ERROR: [generic] a: Unable to download webpage: HTTP Error 470: Blocked by dlish: 10.0.0.1 is a private address (caused by <HTTPError 470: Blocked by dlish>)"},
	{model.ErrBlocked, "ERROR: [generic] a: Unable to download webpage: ('Unable to connect to proxy', OSError('Tunnel connection failed: 470 Blocked by dlish: 10.0.0.1 is a private address'))" + reportHint},
	{model.ErrBlocked, "ERROR: [generic] a: Unable to download webpage: Failed to perform, curl: (7) CONNECT tunnel failed, response 470. See https://curl.se/libcurl/c/libcurl-errors.html first for more details." + reportHint},

	{model.ErrDiskFull, "ERROR: unable to write data: [Errno 28] No space left on device"},
	{model.ErrDiskFull, "av_interleaved_write_frame(): No space left on device\nERROR: Postprocessing: Conversion failed!"},
	{model.ErrDiskFull, "ERROR: unable to open for writing: [Errno 122] Disk quota exceeded: 'media.f137.mp4.part'"},

	{model.ErrRateLimited, "ERROR: [youtube] abc: Sign in to confirm you’re not a bot. Use --cookies-from-browser or --cookies for the authentication. See  https://github.com/yt-dlp/yt-dlp/wiki/FAQ  for how to manually pass cookies"},
	{model.ErrRateLimited, "ERROR: [youtube] abc: Video unavailable. YouTube is requiring a captcha challenge before playback"},
	{model.ErrRateLimited, "ERROR: [youtube] abc: Video unavailable. This content isn't available, try again later. The current session has been rate-limited by YouTube for up to an hour. It is recommended to use `-t sleep` to add a delay between video requests"},
	{model.ErrRateLimited, "ERROR: [vimeo] 1: Unable to download webpage: HTTP Error 429: Too Many Requests (caused by <HTTPError 429: Too Many Requests>)"},

	{model.ErrMembersOnly, "ERROR: [youtube] abc: Join this channel to get access to members-only content like this video, and other exclusive perks."},
	{model.ErrMembersOnly, "ERROR: [youtube] abc: This video is available to this channel's members on level: Supporter (or any higher level). Join this channel to get access"},
	{model.ErrMembersOnly, "ERROR: [example] 1: This video is only available for registered users with the appropriate subscription"},

	{model.ErrNeedsLogin, "ERROR: [youtube] abc: Sign in to confirm your age. This video may be inappropriate for some users. Use --cookies-from-browser or --cookies for the authentication."},
	{model.ErrNeedsLogin, "ERROR: [example] 1: This video is only available for registered users. Use --cookies, --cookies-from-browser, --username and --password"},
	{model.ErrNeedsLogin, "ERROR: [example] 1: Unable to download JSON metadata: HTTP Error 401: Unauthorized (caused by <HTTPError 401: Unauthorized>)"},

	{model.ErrUnavailable, "ERROR: [youtube] abc: Private video. Sign in if you've been granted access to this video. Use --cookies-from-browser or --cookies for the authentication."},
	{model.ErrUnavailable, "ERROR: [youtube] abc: Video unavailable. This video has been removed by the uploader"},
	{model.ErrUnavailable, "ERROR: [youtube] abc: Video unavailable. This video is no longer available because the YouTube account associated with this video has been terminated."},
	{model.ErrUnavailable, "ERROR: [youtube] abc: Video unavailable. The uploader has not made this video available in your country"},
	{model.ErrUnavailable, "ERROR: [example] 1: This video is not available from your location due to geo restriction. You might want to use a VPN or a proxy server (with --proxy) to workaround."},
	{model.ErrUnavailable, "ERROR: [generic] gone: Unable to download webpage: HTTP Error 404: Not Found (caused by <HTTPError 404: Not Found>)"},

	{model.ErrNotLiveYet, "ERROR: [youtube] abc: This live event will begin in 3 hours."},
	{model.ErrNotLiveYet, "ERROR: [youtube] abc: Premieres in 26 minutes"},
	{model.ErrNotLiveYet, "ERROR: [twitch:stream] someone: The channel is not currently live"},

	{model.ErrUnsupported, "ERROR: Unsupported URL: https://example.test/about"},
	{model.ErrUnsupported, "ERROR: [example] 1: This video is DRM protected"},

	{model.ErrNetwork, "ERROR: [generic] a: Unable to download webpage: HTTP Error 503: Service Unavailable (caused by <HTTPError 503: Service Unavailable>)"},
	{model.ErrNetwork, "ERROR: [youtube] abc: Unable to download API page: ('Unable to connect to proxy', OSError('Tunnel connection failed: 502 Could not reach the server'))" + reportHint},
	{model.ErrNetwork, "ERROR: [generic] a: Unable to download webpage: Failed to perform, curl: (7) CONNECT tunnel failed, response 502." + reportHint},
	{model.ErrNetwork, "ERROR: [youtube] abc: Unable to download API page: The read operation timed out (caused by TransportError('The read operation timed out'))" + reportHint},
	{model.ErrNetwork, "ERROR: \r[download] Got error: 1024 bytes read, 70825 more expected. Giving up after 10 retries"},
	{model.ErrNetwork, "ERROR: [generic] a: Unable to download webpage: [Errno 54] Connection reset by peer" + reportHint},

	{model.ErrExtractor, "WARNING: [youtube] abc: nsig extraction failed: Some formats may be missing\nERROR: unable to download video data: HTTP Error 403: Forbidden"},
	{model.ErrExtractor, "ERROR: [example] 1: Unable to extract player data" + reportHint},
	{model.ErrExtractor, "ERROR: [youtube] abc: Requested format is not available. Use --list-formats for a list of available formats"},
	{model.ErrExtractor, "ERROR: [example] 1: An extractor error has occurred. (caused by KeyError('streams'))" + reportHint},
}

func TestClassify(t *testing.T) {
	covered := make([]bool, len(failurePatterns))
	for _, test := range failureCases {
		got := classify(test.stderr)
		if got.Class != test.class {
			t.Errorf("class %s, want %s, for %q", got.Class, test.class, test.stderr)
		}
		if got.Raw != test.stderr {
			t.Errorf("the raw text changed to %q", got.Raw)
		}
		if strings.Contains(got.Message, "ERROR") || strings.Contains(got.Message, "[") {
			t.Errorf("message is not a plain sentence: %q", got.Message)
		}
		for i, known := range failurePatterns {
			if known.message == got.Message && known.class == got.Class {
				covered[i] = true
			}
		}
	}
	for i, known := range failurePatterns {
		if !covered[i] {
			t.Errorf("no test reaches the %s pattern %q", known.class, known.pattern)
		}
	}
}

func TestUnknownFailureStaysVerbatim(t *testing.T) {
	const said = "ERROR: [example] 1: The flux capacitor is misaligned"
	got := classify("WARNING: something harmless timed out\n" + said + "\n")
	if got.Class != model.ErrUnknown || got.Message != "[example] 1: The flux capacitor is misaligned" {
		t.Errorf("got %s %q", got.Class, got.Message)
	}
	if !strings.Contains(got.Raw, said) || !strings.Contains(got.Raw, "harmless") {
		t.Errorf("raw text is incomplete: %q", got.Raw)
	}
	if got := classify(""); got.Class != model.ErrUnknown || got.Message == "" {
		t.Errorf("silence gave %s %q", got.Class, got.Message)
	}
}

// The two packages do not import each other, so this test keeps the number in step.
func TestProxyRefusalStatusIsRecognised(t *testing.T) {
	if egress.StatusRefused != 470 {
		t.Fatal("egress.StatusRefused changed: update failurePatterns")
	}
}
