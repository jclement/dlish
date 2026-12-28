// Package captions reads subtitle files and writes them for a browser. The files come from the internet:
// everything in them is text, never markup, whatever it looks like.
package captions

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Cue is a line or two shown for a time.
type Cue struct {
	Start, End time.Duration
	Text       string // plain text; may hold line breaks
}

const (
	maxBytes = 8 << 20 // a day of dense subtitles is about 3 MB
	maxCues  = 100_000
	maxText  = 2_000 // bytes in one cue
	// blink is shorter than anyone can read. Machine-made subtitles have such cues between the real ones.
	blink = 50 * time.Millisecond
)

// ErrTooLarge means the file is far larger than any real subtitles.
var ErrTooLarge = errors.New("this subtitle file is too large")

var (
	timing = regexp.MustCompile(`^\s*(?:(\d{1,3}):)?(\d{1,2}):(\d{1,2})[,.](\d{1,3})\s*-->\s*(?:(\d{1,3}):)?(\d{1,2}):(\d{1,2})[,.](\d{1,3})`)
	// markup is what players would otherwise act on: tags, and the {\an8} of other formats.
	markup   = regexp.MustCompile(`</?[A-Za-z0-9][^<>]*>|\{\\[^{}]*\}`)
	entities = strings.NewReplacer("&nbsp;", " ", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&lrm;", "", "&rlm;", "", "&amp;", "&")
)

// Read reads an SRT or WebVTT file. Damaged parts are passed over. Cues come back in order, without the
// repeated lines of machine-made subtitles.
func Read(from io.Reader) ([]Cue, error) {
	content, err := io.ReadAll(io.LimitReader(from, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading subtitles: %w", err)
	}
	if len(content) > maxBytes {
		return nil, ErrTooLarge
	}
	text := strings.ToValidUTF8(strings.TrimPrefix(string(content), "\ufeff"), "\ufffd")
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(text), "\n")
	var cues []Cue
	for i := 0; i < len(lines) && len(cues) < maxCues; i++ {
		start, end, ok := readTiming(lines[i])
		if !ok {
			continue
		}
		if startsBlank(lines[i+1:]) {
			i++
		}
		var said []string
		for i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
			i++
			if line := plain(lines[i]); line != "" {
				said = append(said, line)
			}
		}
		if words := Cut(strings.Join(said, "\n"), maxText); words != "" && end > start {
			cues = append(cues, Cue{Start: start, End: end, Text: words})
		}
	}
	slices.SortStableFunc(cues, func(a, b Cue) int { return int(a.Start - b.Start) })
	return withoutRepeats(cues), nil
}

// startsBlank reports whether the lines after a cue's time begin with a blank one and then its text. YouTube writes
// that after each silence, although a blank line ends a cue. Where the next cue follows, this one is just empty.
func startsBlank(lines []string) bool {
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "" {
		return false
	}
	for _, line := range lines[1:min(3, len(lines))] { // a cue may have a number or a name before its time
		if timing.MatchString(line) {
			return false
		}
	}
	return true
}

func readTiming(line string) (start, end time.Duration, ok bool) {
	parts := timing.FindStringSubmatch(line)
	if parts == nil {
		return 0, 0, false
	}
	return clock(parts[1:5]), clock(parts[5:9]), true
}

func clock(parts []string) time.Duration {
	unit := func(i int) time.Duration { value, _ := strconv.Atoi(parts[i]); return time.Duration(value) }
	fraction, _ := strconv.Atoi((parts[3] + "00")[:3])
	return unit(0)*time.Hour + unit(1)*time.Minute + unit(2)*time.Second + time.Duration(fraction)*time.Millisecond
}

func plain(line string) string {
	return strings.Join(strings.Fields(entities.Replace(markup.ReplaceAllString(line, ""))), " ")
}

// Cut shortens a text to this many bytes, and never within a letter.
func Cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

// withoutRepeats undoes the scrolling of machine-made subtitles, where each line is shown first as it is
// spoken and then again above the next one.
func withoutRepeats(cues []Cue) []Cue {
	var kept []Cue
	var shown []string // the lines on screen just before
	var until time.Duration
	for _, cue := range cues {
		lines := strings.Split(cue.Text, "\n")
		fresh := lines
		if len(kept) > 0 && cue.Start-until < 2*blink {
			for overlap := min(len(shown), len(lines)); overlap > 0; overlap-- {
				if slices.Equal(shown[len(shown)-overlap:], lines[:overlap]) {
					fresh = lines[overlap:]
					break
				}
			}
		}
		shown, until = lines, cue.End
		if len(fresh) == 0 {
			last := &kept[len(kept)-1]
			last.End = max(last.End, cue.End)
			continue
		}
		cue.Text = strings.Join(fresh, "\n")
		kept = append(kept, cue)
	}
	return kept
}

var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// WriteVTT writes cues as WebVTT, in which nothing in their text can act as markup or as another cue.
func WriteVTT(to io.Writer, cues []Cue) error {
	var text strings.Builder
	text.WriteString("WEBVTT\n\n")
	for _, cue := range cues {
		fmt.Fprintf(&text, "%s --> %s\n%s\n\n", stamp(cue.Start), stamp(cue.End), escape.Replace(cue.Text))
	}
	_, err := io.WriteString(to, text.String())
	return err
}

func stamp(at time.Duration) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", int(at.Hours()), int(at.Minutes())%60, int(at.Seconds())%60, at.Milliseconds()%1000)
}
