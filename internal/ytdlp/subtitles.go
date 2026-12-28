// Fetching only the subtitles of a video. yt-dlp often reports what it could not fetch as a mere warning and ends
// well, so what matters here is to tell a video that has none from one whose subtitles could not be had today.
package ytdlp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// noneListed is what yt-dlp prints if it read the site's list and nothing on it was asked for.
const noneListed = "There are no subtitles for the requested languages"

var (
	// lostFile is yt-dlp failing on a subtitle file. By then it has read everything about the video.
	lostFile = regexp.MustCompile(`(?i)unable to download video subtitles`)
	// lostPart is a warning that something could not be fetched, so that the list may not be whole.
	lostPart = regexp.MustCompile(`(?i)(unable|failed) to (download|fetch|load|obtain|poll)|http error \d|timed? ?out|giving up after|connection (reset|refused|aborted|broken)`)
	// harmless are warnings that sound like it: a try that is followed by another, and keys that only videos need.
	harmless = regexp.MustCompile(`(?i)\. retrying|(gvs|player) po token`)

	// heldBack is YouTube listing subtitles that it does not hand over. It names the languages of those written by
	// people, and only counts the machine-made ones.
	heldBack      = regexp.MustCompile(`(?i)missing subtitles languages`)
	heldLanguages = regexp.MustCompile(`(?i)subtitles for these languages are missing: ([^.\n]+)`)
	heldAuto      = regexp.MustCompile(`(?i)automatic captions for .* missing`)
)

// Subtitles fetches only the subtitles that req.Profile asks for into req.Dir, and lists them. None means that the
// site lists none in these languages; whatever else kept them away is an error. Its folder must be empty, as a part
// of a subtitle left by an earlier run would pass for the whole.
func (r Runner) Subtitles(ctx context.Context, req Request) ([]File, error) {
	link, err := ParseURL(req.URL)
	if err != nil {
		return nil, err
	}
	args, err := r.subtitlesArgs(req.Profile, link.String())
	if err != nil {
		return nil, err
	}
	var warnings string
	output := limitedBuffer{limit: maxLineBytes}
	if err := r.run(ctx, invocation{args: args, dir: req.Dir, cookies: req.Cookies, stdout: &output, said: &warnings}); err != nil {
		var failed *Error
		if errors.As(err, &failed) && lostFile.MatchString(errorLines(failed.Raw)) {
			return nil, passing(failed, "The site lists subtitles, but did not hand over the file.", true)
		}
		return nil, err
	}
	found, hasEmpty, err := stagedSubtitles(req.Dir)
	if err != nil || len(found) > 0 {
		return found, err
	}
	if hasEmpty {
		return nil, &Error{Class: model.ErrNetwork, Message: "The site handed over an empty subtitle file.", Raw: warnings, OnlySubtitles: true}
	}
	return nil, whyNone(output.data.String(), warnings, req.Profile)
}

// stagedSubtitles lists the subtitles in a folder, and says whether there was an empty one.
func stagedSubtitles(dir string) (found []File, hasEmpty bool, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, localFailure(fmt.Errorf("listing the download folder: %w", err))
	}
	for _, entry := range entries {
		file, ok := identify(entry)
		if !ok || file.Role != RoleSubtitle {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, false, localFailure(fmt.Errorf("looking at a subtitle file: %w", err))
		}
		if info.Size() == 0 {
			hasEmpty = true
			continue
		}
		file.Path = filepath.Join(dir, entry.Name())
		found = append(found, file)
	}
	return found, hasEmpty, nil
}

// whyNone returns nil if a run that ended well without a file means that the site lists none.
func whyNone(output, warnings string, profile model.Profile) error {
	var lost []string
	for line := range strings.Lines(warnings) {
		if lostPart.MatchString(line) && !harmless.MatchString(line) {
			lost = append(lost, strings.TrimSpace(line))
		}
	}
	if len(lost) > 0 {
		failed := classify(strings.Join(lost, "\n"))
		failed.Raw = warnings
		return passing(failed, "Not everything about this video could be read, so dlish does not know whether it has subtitles.", false)
	}
	if isHeldBack(warnings, profile) {
		return &Error{Class: model.ErrUnknown, Message: "The site has subtitles for this video, but did not hand them over.", Raw: warnings}
	}
	if !strings.Contains(output, noneListed) {
		return &Error{Class: model.ErrUnknown, Message: "yt-dlp did not say whether this video has subtitles.", Raw: warnings}
	}
	return nil
}

// isHeldBack reports whether the site kept back subtitles that profile asks for.
func isHeldBack(warnings string, profile model.Profile) bool {
	if !heldBack.MatchString(warnings) {
		return false
	}
	if profile.AutoSubs && heldAuto.MatchString(warnings) {
		return true
	}
	named := heldLanguages.FindStringSubmatch(warnings)
	if named == nil {
		return false
	}
	return slices.ContainsFunc(profile.SubLangs, func(wanted string) bool {
		// As yt-dlp does: see subLang, which allows nothing in it that could not be compiled.
		pattern, err := regexp.Compile("^(?:" + wanted + ")$")
		return err == nil && slices.ContainsFunc(strings.Split(named[1], ","), func(language string) bool {
			return pattern.MatchString(strings.TrimSpace(language))
		})
	})
}

// passing makes sure that a failure to fetch something is tried again. The usual reading of a missing or forbidden
// file, that the video is gone or yt-dlp too old, is wrong if everything else about the video could be read.
func passing(failed *Error, message string, onlySubtitles bool) *Error {
	failed.OnlySubtitles = onlySubtitles
	if !slices.Contains([]model.ErrorClass{model.ErrRateLimited, model.ErrNetwork, model.ErrDiskFull, model.ErrBlocked}, failed.Class) {
		failed.Class, failed.Message = model.ErrNetwork, message
	}
	return failed
}
