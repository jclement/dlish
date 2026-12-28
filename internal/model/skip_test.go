package model

import (
	"testing"
	"time"
)

func TestSkip(t *testing.T) {
	long := Media{Title: "The Advent Calendar: Ad-free!", Duration: time.Hour}
	for name, test := range map[string]struct {
		skip  Skip
		media Media
		want  bool
	}{
		"nothing":                    {Skip{}, Media{IsShort: true, IsMembersOnly: true, LiveStatus: LiveWas}, false},
		"a Short":                    {Skip{Shorts: true}, Media{IsShort: true}, true},
		"not a Short":                {Skip{Shorts: true}, long, false},
		"a replay":                   {Skip{Replays: true}, Media{LiveStatus: LiveWas}, true},
		"a replay in the making":     {Skip{Replays: true}, Media{LiveStatus: LivePost}, true},
		"perhaps a premiere":         {Skip{Replays: true}, Media{LiveStatus: LiveUpcoming}, false},
		"members only":               {Skip{MembersOnly: true}, Media{IsMembersOnly: true}, true},
		"too long":                   {Skip{LongerThan: 59 * time.Minute}, long, true},
		"just short enough":          {Skip{LongerThan: time.Hour, ShorterThan: time.Hour}, long, false},
		"too short":                  {Skip{ShorterThan: 61 * time.Minute}, long, true},
		"unknown length":             {Skip{ShorterThan: time.Minute, LongerThan: time.Hour}, Media{}, false},
		"a word":                     {Skip{Words: []string{"nope", "CALENDAR"}}, long, true},
		"a phrase":                   {Skip{Words: []string{"advent  calendar"}}, long, true},
		"a word with a hyphen by it": {Skip{Words: []string{"ad"}}, long, true},
		"only part of a word":        {Skip{Words: []string{"calend", "vent"}}, long, false},
		"no words at all":            {Skip{Words: []string{"", " - "}}, long, false},
		"another alphabet":           {Skip{Words: []string{"стрим"}}, Media{Title: "Большой СТРИМ"}, true},
	} {
		if got := test.skip.Media(test.media); got != test.want {
			t.Errorf("%s: %t", name, got)
		}
		entry := ListingEntry{Title: test.media.Title, Duration: test.media.Duration, IsShort: test.media.IsShort,
			IsMembersOnly: test.media.IsMembersOnly, LiveStatus: test.media.LiveStatus}
		if got := test.skip.Entry(entry); got != test.want {
			t.Errorf("%s, as listed: %t", name, got)
		}
	}
}
