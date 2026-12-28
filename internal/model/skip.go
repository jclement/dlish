// What a subscription leaves out.
package model

import (
	"slices"
	"strings"
	"time"
	"unicode"
)

// Skip says which videos of a subscription are not wanted. The zero value leaves out none.
type Skip struct {
	Shorts      bool          `json:"shorts,omitempty"`
	Replays     bool          `json:"replays,omitempty"` // of live streams
	MembersOnly bool          `json:"members_only,omitempty"`
	Words       []string      `json:"words,omitempty"` // in the title; a phrase counts as one
	ShorterThan time.Duration `json:"shorter_than,omitempty"`
	LongerThan  time.Duration `json:"longer_than,omitempty"`
}

// IsZero reports whether nothing is left out.
func (s Skip) IsZero() bool {
	return !s.Shorts && !s.Replays && !s.MembersOnly && len(s.Words) == 0 && s.ShorterThan == 0 && s.LongerThan == 0
}

// Media reports whether a video is left out. What its site does not say never counts against it.
func (s Skip) Media(media Media) bool {
	return s.leavesOut(media.Title, media.Duration, media.IsShort, media.IsMembersOnly, media.LiveStatus)
}

// Entry reports whether a listed video is certainly left out. Its own page may still say more.
func (s Skip) Entry(entry ListingEntry) bool {
	return s.leavesOut(entry.Title, entry.Duration, entry.IsShort, entry.IsMembersOnly, entry.LiveStatus)
}

func (s Skip) leavesOut(title string, length time.Duration, isShort, isMembersOnly bool, status LiveStatus) bool {
	return s.Shorts && isShort || s.MembersOnly && isMembersOnly ||
		// A stream still to come may be a premiere, which is an ordinary video once it is over.
		s.Replays && (status == LiveWas || status == LivePost) ||
		length > 0 && (length < s.ShorterThan || s.LongerThan > 0 && length > s.LongerThan) ||
		slices.ContainsFunc(s.Words, func(phrase string) bool { return hasPhrase(title, phrase) })
}

// hasPhrase finds whole words, ignoring case and punctuation, so that "ad" is not found in "Adventure".
func hasPhrase(text, phrase string) bool {
	phrase = plainWords(phrase)
	return phrase != "  " && strings.Contains(plainWords(text), phrase)
}

// plainWords writes the words of a text in lower case with one space around each.
func plainWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	return " " + strings.Join(words, " ") + " "
}
