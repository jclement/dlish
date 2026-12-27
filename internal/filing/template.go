// Naming templates: our own tokens, never yt-dlp's, so titles never reach yt-dlp's path handling
// and the preview uses the same code as the real thing.
package filing

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// Tokens lists what a template may contain, in the order the interface should offer them.
var Tokens = []string{
	"channel", "channel_id", "playlist", "playlist_id", "title", "id", "site", "date", "year",
	"episode", "artist", "album", "track",
}

const (
	idSuffix      = "[{id}]"
	episodeNumber = "S{year}E{episode}"
)

// DefaultTemplate returns the template a layout uses when its library has none. In a show,
// {channel} means the series, so the same template serves channels and playlists.
func DefaultTemplate(layout model.Layout) string {
	switch layout {
	case model.LayoutShow:
		return "{channel} [{channel_id}]/Season {year}/{channel} - S{year}E{episode} - {title} [{id}]"
	case model.LayoutMusicVideo:
		return "{artist}/{title} [{id}]"
	case model.LayoutMusic:
		return "{artist}/{album}/{track} - {title} [{id}]"
	case model.LayoutPlain:
		return "{title} [{id}]"
	default:
		return "{channel}/{date} - {title} [{id}]"
	}
}

var tokenPattern = regexp.MustCompile(`\{([^{}]*)\}`)

// ValidateTemplate reports every problem with a template, in words for the person editing it. An
// empty template is valid and means the layout's default.
func ValidateTemplate(layout model.Layout, template string) error {
	if template == "" {
		return nil
	}
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	for _, found := range tokenPattern.FindAllStringSubmatch(template, -1) {
		if !slices.Contains(Tokens, found[1]) {
			problem("{%s} is not a token dlish knows", found[1])
		}
	}
	literal := tokenPattern.ReplaceAllString(template, "x")
	if strings.ContainsAny(literal, "{}") {
		problem("a { or } is not part of a token")
	}
	if clean(strings.ReplaceAll(literal, "/", "x")) != strings.ReplaceAll(literal, "/", "x") {
		problem(`folder and file names cannot contain \ : ? " * < > | or double spaces`)
	}
	segments := strings.Split(template, "/")
	for _, segment := range segments {
		if segment == "" || strings.Trim(segment, " .") != segment {
			problem("each folder needs a name, and it cannot start or end with a dot or a space")
			break
		}
	}
	file := segments[len(segments)-1]
	if !strings.HasSuffix(file, idSuffix) {
		problem("the file name must end with %s. It keeps names unique, and Jellyfin hides some titles without it", idSuffix)
	}
	switch layout {
	case model.LayoutShow:
		if !strings.Contains(file, episodeNumber) {
			problem("a show's file name needs %s, which is how Jellyfin finds the season and episode", episodeNumber)
		}
		if len(segments) < 2 || !strings.Contains(segments[0], "{channel_id}") {
			problem("a show needs its own folder first, with {channel_id} in its name")
		}
	case model.LayoutMusicVideo:
		if strings.HasPrefix(file, "{artist}") || strings.HasPrefix(file, "{channel}") {
			problem("a music video's file name cannot start with the artist, because Jellyfin would merge the artist's videos into one")
		}
	}
	return errors.Join(problems...)
}

// ---- Rendering ----

// values holds a cleaned value for each token.
type values map[string]string

func (v values) with(token, value string) values {
	changed := make(values, len(v))
	for name, current := range v {
		changed[name] = current
	}
	changed[token] = value
	return changed
}

// render fills in one path segment. An empty value takes its separator or brackets with it, so
// "{track} - {title}" without a track number is just the title.
func render(segment string, v values) string {
	var out strings.Builder
	rest := segment
	for {
		at := tokenPattern.FindStringSubmatchIndex(rest)
		if at == nil {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:at[0]])
		value := v[rest[at[2]:at[3]]]
		rest = rest[at[1]:]
		if value != "" {
			out.WriteString(value)
			continue
		}
		before := out.String()
		switch {
		case strings.HasSuffix(before, "[") && strings.HasPrefix(rest, "]"),
			strings.HasSuffix(before, "(") && strings.HasPrefix(rest, ")"):
			before, rest = strings.TrimRight(before[:len(before)-1], " "), rest[1:]
		case strings.HasPrefix(rest, " - "):
			rest = rest[len(" - "):]
		default:
			before = strings.TrimSuffix(before, " - ")
		}
		out.Reset()
		out.WriteString(before)
	}
}

// renderCapped renders a segment into at most limit bytes. Only the title gives way; if a custom
// template is too long even without one, the end is cut but a closing "[id]" is kept.
func renderCapped(segment string, v values, limit int) string {
	text := finishSegment(render(segment, v))
	titles := strings.Count(segment, "{title}")
	for len(text) > limit && titles > 0 && v["title"] != "" {
		surplus := (len(text) - limit + titles - 1) / titles
		v = v.with("title", truncate(v["title"], len(v["title"])-surplus))
		text = finishSegment(render(segment, v))
	}
	if len(text) <= limit {
		return text
	}
	tail := ""
	if at := strings.LastIndex(text, " ["); at > 0 && strings.HasSuffix(text, "]") && len(text)-at < limit {
		tail = text[at:]
	}
	return finishSegment(truncate(strings.TrimSuffix(text, tail), limit-len(tail)) + tail)
}
