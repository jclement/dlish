package ytdlp

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// ---- Fixed arguments ----

// outputTemplate is literal so that no title ever reaches yt-dlp's path handling. Sidecars become
// media.en.srt, media.jpg and media.info.json.
const outputTemplate = mediaStem + ".%(ext)s"

// webProtocols keeps to downloads that use the proxy. yt-dlp would hand rtmp and similar links to
// ffmpeg or rtmpdump, which connect by themselves. The address needs its own check: every variant in
// an HLS playlist is labelled m3u8, whatever its address is.
const webProtocols = `[protocol~='^(https?|m3u8|ism|f4m|bunnycdn|soopvod)'][url~='^https?://']`

// guardArgs keep ffmpeg behind the proxy, which it uses only for http and https. The formats are
// filtered by webProtocols, but ffmpeg also gets subtitles and playlists that yt-dlp cannot read
// itself, and what it finds inside those may name any address.
var guardArgs = []string{
	// tcp is what http runs on. Without this list a page can answer with a session description (SDP), for
	// which ffmpeg opens sockets to the addresses in it. https is missing because ffmpeg reaches it
	// through its httpproxy protocol, and a playlist can use that to connect to any address.
	//
	// Some formats open the addresses inside them without a check of their own, IMF for one, and tcp has
	// to be allowed. So the formats are limited too: to HLS, what its segments can be, and the plain files
	// that clips are cut from. ffmpeg knows mp4 and m4a as mov, and webm as matroska.
	"--downloader-args", "ffmpeg_i:-protocol_whitelist http,tcp,crypto,data -format_whitelist hls,mpegts,mov,matroska,aac,mp3,ac3,eac3,webvtt",
	// So yt-dlp must read playlists itself. It gives those labelled "m3u8" to ffmpeg otherwise.
	"--downloader", "m3u8:native",
	// Not rtmpdump, which knows no proxy. ffmpeg then refuses, because of the list above.
	"--downloader", "rtmp:ffmpeg",
	// A stream may have started since the lookup, and would be recorded for ever. The plain form of this
	// option skips the video and reports success; this one ends with exitRefused.
	"--break-match-filters", "!is_live",
}

// exitRefused is how yt-dlp ends when --break-match-filters stopped it.
const exitRefused = 101

// sponsorCategories are the segments people mean by "sponsor". Intros and jokes stay unmarked.
const sponsorCategories = "sponsor,selfpromo,interaction"

// Prefixes of the machine-readable lines we ask yt-dlp to print.
const (
	downloadPrefix    = "DLISH-DL "
	postprocessPrefix = "DLISH-PP "
)

// commonArgs apply to every run. The proxy is not here: it carries a credential, and arguments are
// visible to every user of the machine, so it goes in through standard input. See Runner.command.
func (r Runner) commonArgs() []string {
	args := []string{
		"--ignore-config", "--no-plugin-dirs", "--no-remote-components",
		"--config-locations", "-",
		"--encoding", "utf-8", "--color", "never",
		"--socket-timeout", "30",
		"--no-playlist", // a link to a video inside a playlist means the video
	}
	if r.CacheDir != "" {
		args = append(args, "--cache-dir", r.CacheDir)
	} else {
		args = append(args, "--no-cache-dir")
	}
	if r.FFmpeg != "" {
		args = append(args, "--ffmpeg-location", r.FFmpeg)
	}
	return args
}

func (r Runner) probeArgs(link string) []string {
	args := append(r.commonArgs(),
		"--dump-single-json", "--flat-playlist",
		// Without this a scheduled stream is an error that hides its start time.
		"--ignore-no-formats-error",
		// YouTube's lists say "2 months ago", which is enough to leave out what is certainly too old.
		"--extractor-args", "youtubetab:approximate_date",
	)
	if r.ListOnly > 0 {
		args = append(args, "--playlist-end", strconv.Itoa(r.ListOnly))
	}
	return append(args, "--", link)
}

func (r Runner) downloadArgs(profile model.Profile, link string) ([]string, error) {
	profileArgs, err := profileArgs(profile)
	if err != nil {
		return nil, err
	}
	args := append(r.commonArgs(),
		"--playlist-items", "1", // some sites wrap a single video in a list
		"--output", outputTemplate,
		"--write-info-json", "--no-write-playlist-metafiles",
		"--write-thumbnail", "--convert-thumbnails", "jpg",
		"--newline", "--progress-delta", "0.5",
		"--progress-template", "download:"+downloadPrefix+"%(progress)j",
		"--progress-template", "postprocess:"+postprocessPrefix+"%(progress)j",
	)
	args = append(args, guardArgs...)
	args = append(args, profileArgs...)
	return append(args, "--", link), nil
}

// subtitlesArgs fetch a video's subtitles and nothing else. There is no --ignore-no-formats-error: it would turn
// a refusal, such as a check for bots, into a video that seems to have no subtitles.
func (r Runner) subtitlesArgs(profile model.Profile, link string) ([]string, error) {
	extra, errExtra := NormalizeExtraArgs(profile.ExtraArgs)
	languages, errLanguages := languageArgs(profile)
	if err := errors.Join(errExtra, errLanguages); err != nil {
		return nil, err
	}
	if len(languages) == 0 {
		return nil, errors.New("choose at least one subtitle language")
	}
	args := append(r.commonArgs(), "--playlist-items", "1", "--output", outputTemplate, "--skip-download")
	args = append(args, guardArgs...)
	args = append(args, extra...)
	args = append(args, languages...)
	return append(args, "--", link), nil
}

// ---- Profile ----

// subLang is a language tag, or one followed by ".*" for all its variants. yt-dlp treats these
// as regular expressions and a leading "-" as an exclusion, hence the narrow form.
var subLang = regexp.MustCompile(`^[A-Za-z0-9]+([-_][A-Za-z0-9]+)*(\.\*)?$`)

// ValidateProfile reports the first setting yt-dlp should not be given. The text is fit to show.
func ValidateProfile(profile model.Profile) error {
	_, err := profileArgs(profile)
	return err
}

func profileArgs(profile model.Profile) ([]string, error) {
	extra, err := NormalizeExtraArgs(profile.ExtraArgs)
	if err != nil {
		return nil, err
	}
	if profile.MaxHeight < 0 {
		return nil, fmt.Errorf("maximum height %d is not possible", profile.MaxHeight)
	}
	args := extra
	if profile.AudioOnly {
		args = append(args,
			"--format", "ba"+webProtocols+"/b"+webProtocols,
			"--extract-audio", "--embed-metadata",
			// Otherwise .mka files get the info.json of the run, cookies and signed addresses included.
			"--no-embed-info-json",
			// A plain link can itself be signed, and its page address would become a tag.
			"--parse-metadata", "%(extractor_key)s:^Generic(?P<meta_purl>)(?P<meta_comment>)$",
		)
	} else {
		args = append(args,
			"--format", "bv*"+webProtocols+"+ba"+webProtocols+"/b"+webProtocols,
			"--merge-output-format", "mkv", "--remux-video", "mkv",
			"--embed-chapters",
		)
		if profile.MaxHeight > 0 {
			// "res" compares the shorter side, so a vertical video is judged fairly, and it falls back
			// to the smallest larger format where a filter would find nothing. yt-dlp puts the last
			// --format-sort first, so this outranks one in ExtraArgs.
			args = append(args, "--format-sort", "res:"+strconv.Itoa(profile.MaxHeight))
		}
	}
	subtitles, err := languageArgs(profile)
	if err != nil {
		return nil, err
	}
	args = append(args, subtitles...)
	if profile.SponsorBlock {
		args = append(args, "--sponsorblock-mark", sponsorCategories)
	}
	return args, nil
}

// languageArgs asks for a profile's subtitles, if it wants any.
func languageArgs(profile model.Profile) ([]string, error) {
	if len(profile.SubLangs) == 0 {
		return nil, nil
	}
	for _, lang := range profile.SubLangs {
		if !subLang.MatchString(lang) {
			return nil, fmt.Errorf("subtitle language %q is not a language code such as en or pt-BR", lang)
		}
	}
	args := []string{"--write-subs", "--sub-langs", strings.Join(profile.SubLangs, ","), "--convert-subs", "srt"}
	if profile.AutoSubs {
		args = append(args, "--write-auto-subs")
	}
	return args, nil
}

// ---- Extra arguments ----

// extraOption checks the value of one permitted option.
type extraOption struct {
	valid func(value string) bool
	hint  string
}

// extraOptions is the whole list. Names must match exactly: yt-dlp accepts abbreviations, so a
// list of forbidden names would not hold.
var extraOptions = map[string]extraOption{
	"--format-sort":          {matches(`^[+A-Za-z0-9_:.,~-]{1,200}$`), "sort fields such as vcodec:h264,res"},
	"--limit-rate":           {matches(`^[0-9]{1,9}(\.[0-9]{1,3})?[KMG]?$`), "a speed such as 5M"},
	"--sleep-requests":       {numberUpTo(60), "seconds from 0 to 60"},
	"--concurrent-fragments": {matches(`^([1-9]|1[0-6])$`), "a number from 1 to 16"},
	"--impersonate":          {matches(`^[A-Za-z0-9.-]{1,30}(:[A-Za-z0-9.-]{1,30})?$`), "a browser such as chrome"},
	"--extractor-args":       {validExtractorArgs, "a supported setting such as youtube:player_client=web"},
}

// extractorKeys are the extractor settings that only choose between yt-dlp's own behaviours. Those
// that take addresses or tokens stay out.
var extractorKeys = map[string][]string{
	"youtube":    {"player_client", "player_skip", "skip", "lang", "formats"},
	"youtubetab": {"skip"},
	"generic":    {"impersonate"},
}

var extractorValue = regexp.MustCompile(`^[A-Za-z0-9_,.:-]{1,200}$`)

func matches(pattern string) func(string) bool {
	return regexp.MustCompile(pattern).MatchString
}

func numberUpTo(limit float64) func(string) bool {
	plain := matches(`^[0-9]{1,3}(\.[0-9]{1,3})?$`)
	return func(value string) bool {
		number, err := strconv.ParseFloat(value, 64)
		return err == nil && plain(value) && number <= limit
	}
}

func validExtractorArgs(value string) bool {
	extractor, settings, _ := strings.Cut(value, ":")
	keys, known := extractorKeys[extractor]
	if !known {
		return false
	}
	for setting := range strings.SplitSeq(settings, ";") {
		key, choice, _ := strings.Cut(setting, "=")
		if !slices.Contains(keys, key) || !extractorValue.MatchString(choice) {
			return false
		}
	}
	return true
}

// NormalizeExtraArgs checks a user's extra yt-dlp options against the allowlist and returns them
// as "--name=value". It accepts that form or a name and value in two entries. The error is fit to
// show beside the setting.
func NormalizeExtraArgs(extra []string) ([]string, error) {
	var args []string
	for i := 0; i < len(extra); i++ {
		name, value, joined := strings.Cut(extra[i], "=")
		option, known := extraOptions[name]
		if !known {
			return nil, fmt.Errorf("%q is not an option dlish allows", name)
		}
		if !joined {
			i++
			if i == len(extra) {
				return nil, fmt.Errorf("%s needs a value: %s", name, option.hint)
			}
			value = extra[i]
		}
		if !option.valid(value) {
			return nil, fmt.Errorf("%s cannot be %q: use %s", name, value, option.hint)
		}
		args = append(args, name+"="+value)
	}
	return args, nil
}
