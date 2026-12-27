// Package filing names downloaded media and moves it into a library. It is the only code that
// writes inside a library. Two promises shape it: nothing that exists is ever overwritten, and a
// crash at any moment can be finished later. See docs/design/02-library-and-jellyfin.md.
//
// This file turns text from the internet into names that every common filesystem accepts.
package filing

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	// maxBaseBytes leaves room for sidecar suffixes below the usual 255-byte limit. It is bytes,
	// not characters: 100 Japanese characters are 300 bytes.
	maxBaseBytes = 200
	// maxValueBytes caps every value except the title, so a long channel name cannot squeeze out
	// the title and the ID.
	maxValueBytes = 80
	// maxIDBytes is far above any real ID; generic extractors sometimes use a whole URL.
	maxIDBytes = 64
)

// clean makes one value safe inside a file name. "/ \ :" become "-", characters SMB forbids and
// control characters go, and other Unicode stays.
func clean(value string) string {
	value = norm.NFC.String(strings.ToValidUTF8(value, ""))
	value = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune(`/\:`, r):
			return '-'
		case strings.ContainsRune("\t\n\v\f\r", r):
			return ' '
		case strings.ContainsRune(`?"*<>|`, r) || unicode.IsControl(r):
			return -1
		}
		return r
	}, value)
	for strings.Contains(value, "  ") {
		value = strings.ReplaceAll(value, "  ", " ")
	}
	// Dropping a character can leave two others that now compose.
	return strings.Trim(norm.NFC.String(value), " ")
}

// cleanID is clean for IDs, where two different inputs must not become one name. An ID that had
// to change gets a short hash of the original.
func cleanID(id string) string {
	safe := strings.Trim(clean(id), " .") // an ID of "." alone would vanish as a folder name
	if safe == id && len(id) <= maxIDBytes {
		return id
	}
	return strings.TrimLeft(truncate(safe, maxIDBytes-9)+"-"+shortHash(id), "-")
}

func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:4])
}

// windowsDevice matches names Windows reserves, with or without an extension.
var windowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|(com|lpt)[0-9¹²³]) *(\.|$)`)

// finishSegment applies the rules that concern a whole file or folder name rather than one value.
// Leading dots go too: they would hide the folder from Jellyfin, or collide with .dlish itself.
func finishSegment(segment string) string {
	segment = strings.Trim(norm.NFC.String(segment), " .")
	if windowsDevice.MatchString(segment) {
		return "_" + segment
	}
	return segment
}

// truncate cuts text to at most limit bytes without splitting a character, including emoji and
// letters built from several code points.
func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	atRune := limit
	for !utf8.RuneStart(text[atRune]) {
		atRune--
	}
	cut := atRune
	for cut > 0 && splitsCharacter(text, cut) {
		_, size := utf8.DecodeLastRuneInString(text[:cut])
		cut -= size
	}
	if cut == 0 {
		cut = atRune // one endless combining sequence: any rune boundary will do
	}
	return strings.TrimRight(text[:cut], " ")
}

const zeroWidthJoiner = '\u200d'

// splitsCharacter approximates the Unicode grapheme rules closely enough for titles.
func splitsCharacter(text string, cut int) bool {
	next, _ := utf8.DecodeRuneInString(text[cut:])
	previous, _ := utf8.DecodeLastRuneInString(text[:cut])
	return previous == zeroWidthJoiner || next == zeroWidthJoiner ||
		unicode.Is(unicode.M, next) ||
		next >= 0x1F3FB && next <= 0x1F3FF || // skin tones
		next >= 0xE0020 && next <= 0xE007F // flag tags
}

// foldKey is equal for names that a case-insensitive or decomposing filesystem would confuse.
func foldKey(name string) string { return strings.ToLower(norm.NFC.String(name)) }

func hasPrefixFold(text, prefix string) bool {
	return prefix != "" && strings.HasPrefix(foldKey(text), foldKey(prefix))
}
