// The sentences people read beside their rules. Voice: docs/design/03-ux.md. Say what is so, in
// plain words, about the link rather than about the rule.
package routing

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jclement/dlish/internal/model"
)

var kindText = map[string]string{
	string(model.KindVideo): "it is a video",
	string(model.KindLive):  "it is a live stream",
	string(model.KindAudio): "it is audio only",
}

var sourceText = map[string]string{
	string(model.SourceOneOff):   "it is a one-off link",
	string(model.SourceChannel):  "it comes from a channel",
	string(model.SourcePlaylist): "it comes from a playlist",
}

var unknownText = map[Condition]string{
	ConditionKind:        "the site does not say what kind of media it is",
	ConditionSource:      "it is not known how it was added",
	ConditionSite:        "the site is not known",
	ConditionChannel:     "the site does not name a channel",
	ConditionPlaylist:    "it is not in a playlist",
	ConditionURL:         "the link is not known",
	ConditionLongerThan:  "the length is not known",
	ConditionShorterThan: "the length is not known",
}

// describe says what the link actually is, which reads correctly whether or not that matched.
func describe(fact Fact) string {
	if fact.Actual == "" {
		return unknownText[fact.Condition]
	}
	switch fact.Condition {
	case ConditionKind:
		return firstOf(kindText[fact.Actual], "it is "+fact.Actual)
	case ConditionSource:
		return firstOf(sourceText[fact.Actual], "it comes from "+fact.Actual)
	case ConditionURL:
		return "the link is " + fact.Actual
	case ConditionLongerThan, ConditionShorterThan:
		return "it is " + fact.Actual + " long"
	default:
		return fmt.Sprintf("the %s is %s", fact.Condition, fact.Actual)
	}
}

// describeAll joins facts with "and". Two length limits say the same thing, so repeats are dropped.
func describeAll(facts []Fact) string {
	var parts []string
	for _, fact := range facts {
		text := describe(fact)
		if len(parts) == 0 || parts[len(parts)-1] != text {
			parts = append(parts, text)
		}
	}
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	last := len(parts) - 1
	return strings.Join(parts[:last], ", ") + " and " + parts[last]
}

// formatLength writes a duration as people say it: "45 s", "58 min", "2 h 14 min". Seconds are
// kept whenever there are any, so "No. It is 40 min long." never appears for a 40 min limit that
// the video in fact passed by a few seconds.
func formatLength(length time.Duration) string {
	if length <= 0 {
		return ""
	}
	length = length.Round(time.Second)
	units := []struct {
		amount time.Duration
		name   string
	}{{length / time.Hour, "h"}, {length % time.Hour / time.Minute, "min"}, {length % time.Minute / time.Second, "s"}}
	var parts []string
	for _, unit := range units {
		if unit.amount > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", unit.amount, unit.name))
		}
	}
	if len(parts) == 0 {
		return "under 1 s"
	}
	return strings.Join(parts, " ")
}

func capitalise(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}
