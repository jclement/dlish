package ytdlp

import (
	"errors"
	"regexp"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// Error is a failed run, in terms a person and the queue can act on.
type Error struct {
	Class   model.ErrorClass
	Message string // one plain sentence, or yt-dlp's own words when dlish does not know the failure
	Raw     string // everything yt-dlp said, without the proxy credential
	// OnlySubtitles means that the video could be had, and only a subtitle file could not.
	OnlySubtitles bool
	cause         error
}

func (e *Error) Error() string { return e.Message }

// Unwrap gives the context error of a cancelled run.
func (e *Error) Unwrap() error { return e.cause }

// failurePattern maps wording to meaning.
type failurePattern struct {
	class   model.ErrorClass
	pattern *regexp.Regexp
	message string
}

func failure(class model.ErrorClass, pattern, message string) failurePattern {
	return failurePattern{class: class, pattern: regexp.MustCompile(`(?i)` + pattern), message: message}
}

var botCheck = failure(model.ErrRateLimited, `confirm you.{1,3}re not a bot|captcha`,
	"The site wants proof that dlish is not a bot. Waiting usually helps.")

// IsBotCheck reports whether a site refused because it took dlish for a bot. That says something about
// this address on the internet and nothing about yt-dlp.
func IsBotCheck(err error) bool {
	var failed *Error
	return errors.As(err, &failed) && failed.Class == botCheck.class && failed.Message == botCheck.message
}

var diskFull = failure(model.ErrDiskFull, `no space left on device|disk quota exceeded|\berrno (28|122|69)\b`,
	"The disk is full.")

// notAllowed is ffmpeg refusing a protocol or format that guardArgs leaves out.
var notAllowed = failure(model.ErrUnsupported, `(Protocol '[^']*'|Format) not on whitelist`,
	"Only ffmpeg can download this video, by connecting in a way that dlish does not allow, to protect your network.")

// failurePatterns is checked from the top, so the specific comes before the general. yt-dlp's exit
// codes say almost nothing, and it adds "please report this issue" to network trouble as well as
// real defects, so that phrase is the last resort.
var failurePatterns = []failurePattern{
	// 470 is egress.StatusRefused; curl and ffmpeg repeat only the number.
	failure(model.ErrBlocked, `blocked by dlish|(HTTP Error|response|failed:) 470\b`,
		"This address is on your local network, which dlish does not allow. Add it to the allowed networks if you trust it."),
	diskFull,

	botCheck,
	failure(model.ErrRateLimited, `HTTP Error 429|response 429|too many requests|rate.?limit`,
		"The site is limiting how much dlish may download. Waiting helps."),

	failure(model.ErrMembersOnly, `members.only|available to this channel's members|join this channel|only available (for|to) (subscribers|patrons|members)|with the appropriate subscription|subscriber.only`,
		"Only paying members of this channel can watch this."),
	failure(model.ErrUnavailable, `private video|video is private|this playlist is private|playlist does not exist`,
		"This is private."),
	failure(model.ErrNeedsLogin, `confirm your age|age.restricted|inappropriate for some users`,
		"The site asks for a signed-in adult account. Add cookies for this site to continue."),

	failure(model.ErrUnavailable, `(in|from) your (country|location|region)|geo.?restrict|geo.?block|blocked it in your country`,
		"The site does not offer this in your country."),
	failure(model.ErrNotLiveYet, `live event will begin|premieres in|premiere will begin|scheduled for|(channel|user|stream|room) is (not currently live|currently offline|offline)|not currently live|has not started yet`,
		"This stream has not started yet."),
	failure(model.ErrUnavailable, `removed by|has been (removed|deleted|terminated)|account.{1,60}terminated|no longer available|copyright (claim|grounds)|video (is )?unavailable|this video is(n't| not) available|does not exist|HTTP Error (404|410)`,
		"This is no longer available."),
	failure(model.ErrNeedsLogin, `HTTP Error 401|log.?in required|sign in|registered users|requires? (authentication|login|you to log in)|--cookies`,
		"The site only shows this to people who are signed in. Add cookies for this site to continue."),

	failure(model.ErrUnsupported, `unsupported URL|is not a valid URL|no video could be found|there('s| is) no video`,
		"There is no video on this page that dlish can download."),
	failure(model.ErrUnsupported, `\bDRM\b`,
		"This video is copy-protected and cannot be downloaded."),

	failure(model.ErrNetwork, `HTTP Error 5\d\d|response 5\d\d|failed: 5\d\d|server returned 5`,
		"The site had a problem or could not be reached."),
	failure(model.ErrNetwork, `timed? ?out|name resolution|getaddrinfo|connection (reset|refused|aborted|broken)|network is unreachable|no route to host|remote end closed|incompleteread|bytes read, \d+ more expected|unexpected.eof|EOF occurred|transporterror|unable to connect to proxy|unable to communicate with SponsorBlock`,
		"The connection to the site failed."),

	failure(model.ErrExtractor, `HTTP Error 403|response 403|403 forbidden|unable to extract|signature extraction failed|nsig extraction|challenge solving failed|failed to (parse|extract)|no video formats found|requested format is not available|only images are available|an extractor error|downloaded file is empty|please report this issue`,
		"The site has changed in a way this version of yt-dlp does not understand."),
}

// classify turns what yt-dlp printed into an Error.
func classify(stderr string) *Error {
	raw := strings.TrimSpace(stderr)
	subject := errorLines(raw)
	if subject == "" {
		subject = raw // it failed without saying "ERROR", or ran out of formats with only a warning
	}
	for _, known := range failurePatterns {
		if known.pattern.MatchString(subject) {
			return &Error{Class: known.class, Message: known.message, Raw: raw}
		}
	}
	// ffmpeg prints these itself, and yt-dlp then reports only that ffmpeg failed.
	for _, known := range []failurePattern{diskFull, notAllowed} {
		if known.pattern.MatchString(raw) {
			return &Error{Class: known.class, Message: known.message, Raw: raw}
		}
	}
	message := subject
	if message == "" {
		message = "yt-dlp stopped without saying why."
	}
	return &Error{Class: model.ErrUnknown, Message: message, Raw: raw}
}

// errorLines keeps the lines yt-dlp marked as errors, without the mark. Warnings are left out: a
// harmless one often precedes the real cause.
func errorLines(text string) string {
	var lines []string
	for line := range strings.Lines(text) {
		if message, found := strings.CutPrefix(line, "ERROR: "); found {
			lines = append(lines, strings.TrimSpace(message))
		}
	}
	return strings.Join(lines, "\n")
}
