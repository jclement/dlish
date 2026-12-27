package routing

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const defaultLibrary = 99

func concert() *model.Media {
	return &model.Media{
		Extractor: "youtube", ID: "dQx3", URL: "https://www.youtube.com/watch?v=dQx3", Site: "youtube.com",
		Channel: "Night Bus Sessions", ChannelID: "UCnight", Kind: model.KindVideo, Duration: 58 * time.Minute,
	}
}

func course() *model.Listing {
	return &model.Listing{ID: "PLcourse", Title: "Dovetail Course", URL: "https://youtube.com/playlist?list=PLcourse",
		Site: "youtube.com", Channel: "Copper Kettle", ChannelID: "UCkettle", Source: model.SourcePlaylist}
}

func rule(id int64, match model.Match) model.Rule {
	return model.Rule{ID: id, Position: int(id), LibraryID: id * 10, Match: match}
}

func TestEvaluateEachCondition(t *testing.T) {
	live := concert()
	live.Kind, live.Duration = model.KindLive, 0
	nameless := concert()
	nameless.Channel, nameless.ChannelID = "", ""
	cases := map[string]struct {
		media   *model.Media
		source  model.Source
		listing *model.Listing
		match   model.Match
		outcome Outcome
		text    string
	}{
		"kind fits":        {concert(), model.SourceOneOff, nil, model.Match{Kinds: []model.Kind{model.KindLive, model.KindVideo}}, Fits, "Fits: it is a video."},
		"kind fails":       {concert(), model.SourceOneOff, nil, model.Match{Kinds: []model.Kind{model.KindAudio}}, No, "No. It is a video."},
		"source fits":      {nil, model.SourceChannel, course(), model.Match{Sources: []model.Source{model.SourceChannel}}, Fits, "Fits: it comes from a channel."},
		"source fails":     {concert(), model.SourceOneOff, nil, model.Match{Sources: []model.Source{model.SourceChannel}}, No, "No. It is a one-off link."},
		"site fits":        {concert(), model.SourceOneOff, nil, model.Match{Sites: []string{"WWW.YouTube.com"}}, Fits, "Fits: the site is youtube.com."},
		"site is exact":    {concert(), model.SourceOneOff, nil, model.Match{Sites: []string{"music.youtube.com"}}, No, "No. The site is youtube.com."},
		"channel by ID":    {concert(), model.SourceOneOff, nil, model.Match{Channels: []model.NamedID{{ID: "UCnight", Name: "Old Name"}}}, Fits, "Fits: the channel is Night Bus Sessions."},
		"ID beats name":    {concert(), model.SourceOneOff, nil, model.Match{Channels: []model.NamedID{{ID: "UCother", Name: "Night Bus Sessions"}}}, No, "No. The channel is Night Bus Sessions."},
		"name, any case":   {concert(), model.SourceOneOff, nil, model.Match{Channels: []model.NamedID{{Name: "night bus sessions"}}}, Fits, "Fits: the channel is Night Bus Sessions."},
		"no channel":       {nameless, model.SourceOneOff, nil, model.Match{Channels: []model.NamedID{{Name: "X"}}}, No, "No. The site does not name a channel."},
		"playlist fits":    {nil, model.SourcePlaylist, course(), model.Match{Playlists: []model.NamedID{{ID: "PLcourse"}}}, Fits, "Fits: the playlist is Dovetail Course."},
		"no playlist":      {concert(), model.SourceOneOff, nil, model.Match{Playlists: []model.NamedID{{ID: "PLcourse"}}}, No, "No. It is not in a playlist."},
		"URL fits":         {concert(), model.SourceOneOff, nil, model.Match{URLContains: []string{"/WATCH"}}, Fits, "Fits: the link is https://www.youtube.com/watch?v=dQx3."},
		"longer fits":      {concert(), model.SourceOneOff, nil, model.Match{LongerThan: 40 * time.Minute}, Fits, "Fits: it is 58 min long."},
		"longer is strict": {concert(), model.SourceOneOff, nil, model.Match{LongerThan: 58 * time.Minute}, No, "No. It is 58 min long."},
		"unknown length":   {live, model.SourceOneOff, nil, model.Match{ShorterThan: time.Hour}, No, "No. The length is not known."},
		"between":          {concert(), model.SourceOneOff, nil, model.Match{LongerThan: time.Minute, ShorterThan: time.Hour}, Fits, "Fits: it is 58 min long."},
		"no conditions":    {concert(), model.SourceOneOff, nil, model.Match{}, Skipped, "Skipped. This rule has no conditions."},
		"two facts": {concert(), model.SourceOneOff, nil,
			model.Match{Channels: []model.NamedID{{ID: "UCnight"}}, LongerThan: 40 * time.Minute}, Fits,
			"Fits: the channel is Night Bus Sessions and it is 58 min long."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Evaluate(tc.media, tc.source, tc.listing, []model.Rule{rule(1, tc.match)}, defaultLibrary)
			verdict := got.Verdicts[0]
			if verdict.Outcome != tc.outcome || verdict.Text != tc.text {
				t.Fatalf("got %s %q, want %s %q", verdict.Outcome, verdict.Text, tc.outcome, tc.text)
			}
			wantLibrary := int64(defaultLibrary)
			if tc.outcome == Fits {
				wantLibrary = 10
			}
			if got.LibraryID != wantLibrary {
				t.Errorf("library = %d, want %d", got.LibraryID, wantLibrary)
			}
			if (verdict.Failed != nil) != (tc.outcome == No) {
				t.Errorf("Failed = %+v for outcome %s", verdict.Failed, tc.outcome)
			}
		})
	}
}

// Every rule gets a verdict, the first fit wins, and position decides rather than slice order.
func TestEvaluateOrderAndVerdicts(t *testing.T) {
	rules := []model.Rule{
		rule(3, model.Match{Sites: []string{"youtube.com"}}),
		rule(2, model.Match{Channels: []model.NamedID{{ID: "UCnight"}}, LongerThan: 40 * time.Minute}),
		rule(1, model.Match{Sites: []string{"youtube.com"}, Kinds: []model.Kind{model.KindAudio}}),
	}
	before := reflect.ValueOf(rules).Index(0).Interface()
	got := Evaluate(concert(), model.SourceOneOff, nil, rules, defaultLibrary)
	if got.RuleID != 2 || got.LibraryID != 20 {
		t.Fatalf("winner = rule %d library %d", got.RuleID, got.LibraryID)
	}
	var outcomes []Outcome
	for _, verdict := range got.Verdicts {
		outcomes = append(outcomes, verdict.Outcome)
	}
	if want := []Outcome{No, Fits, NotReached}; !reflect.DeepEqual(outcomes, want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	if !reflect.DeepEqual(before, rules[0]) {
		t.Error("Evaluate reordered the caller's rules")
	}
}

// A series must not scatter: rules about one video never decide where a listing goes.
func TestListingSkipsRulesAboutOneVideo(t *testing.T) {
	rules := []model.Rule{
		rule(1, model.Match{Kinds: []model.Kind{model.KindLive}}),
		rule(2, model.Match{Channels: []model.NamedID{{ID: "UCkettle"}}, LongerThan: time.Minute}),
		rule(3, model.Match{Channels: []model.NamedID{{ID: "UCkettle"}}}),
	}
	for name, media := range map[string]*model.Media{"whole": nil, "with a video": concert()} {
		got := Evaluate(media, model.SourcePlaylist, course(), rules, defaultLibrary)
		if got.Verdicts[0].Outcome != Skipped || got.Verdicts[1].Outcome != Skipped {
			t.Errorf("%s: verdicts = %+v", name, got.Verdicts)
		}
	}
	if got := Evaluate(nil, model.SourcePlaylist, course(), rules, defaultLibrary); got.RuleID != 3 {
		t.Errorf("winner = %d, want 3", got.RuleID)
	}
}

func TestValidate(t *testing.T) {
	good := rule(1, model.Match{Sites: []string{"youtube.com"}})
	if err := Validate(good); err != nil {
		t.Fatalf("valid rule: %v", err)
	}
	cases := map[string]struct {
		match model.Match
		want  string
	}{
		"empty":           {model.Match{}, "at least one condition"},
		"unknown kind":    {model.Match{Kinds: []model.Kind{"film"}}, "not a kind"},
		"unknown source":  {model.Match{Sources: []model.Source{"radio"}}, "not a source"},
		"URL as site":     {model.Match{Sites: []string{"https://youtube.com/"}}, "host name"},
		"blank channel":   {model.Match{Channels: []model.NamedID{{Name: " "}}}, "channel needs"},
		"blank playlist":  {model.Match{Playlists: []model.NamedID{{}}}, "playlist needs"},
		"blank URL text":  {model.Match{URLContains: []string{""}}, "cannot be empty"},
		"negative length": {model.Match{LongerThan: -1}, "negative"},
		"impossible":      {model.Match{LongerThan: time.Hour, ShorterThan: time.Minute}, "nothing is both"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Validate(rule(1, tc.match)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	if err := Validate(model.Rule{Match: good.Match}); err == nil {
		t.Error("a rule without a library was accepted")
	}
}

func TestFindUnreachable(t *testing.T) {
	site := func(names ...string) model.Match { return model.Match{Sites: names} }
	cases := map[string]struct {
		earlier, later model.Match
		covered        bool
	}{
		"same":              {site("a.com"), site("a.com"), true},
		"subset":            {site("a.com", "b.com"), site("b.com"), true},
		"superset":          {site("b.com"), site("a.com", "b.com"), false},
		"extra condition":   {site("a.com"), model.Match{Sites: []string{"a.com"}, LongerThan: time.Hour}, true},
		"different":         {site("a.com"), model.Match{LongerThan: time.Hour}, false},
		"longer covers":     {model.Match{LongerThan: time.Hour}, model.Match{LongerThan: 2 * time.Hour}, true},
		"longer does not":   {model.Match{LongerThan: 2 * time.Hour}, model.Match{LongerThan: time.Hour}, false},
		"shorter covers":    {model.Match{ShorterThan: 2 * time.Hour}, model.Match{ShorterThan: time.Hour}, true},
		"no upper limit":    {model.Match{ShorterThan: time.Hour}, model.Match{LongerThan: time.Minute}, false},
		"URL part":          {model.Match{URLContains: []string{"/live"}}, model.Match{URLContains: []string{"x/LIVE/y"}}, true},
		"name is not an ID": {model.Match{Channels: []model.NamedID{{Name: "A"}}}, model.Match{Channels: []model.NamedID{{ID: "1", Name: "A"}}}, false},
		"empty hides none":  {model.Match{}, site("a.com"), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := FindUnreachable([]model.Rule{rule(1, tc.earlier), rule(2, tc.later)})
			if (len(got) == 1) != tc.covered {
				t.Fatalf("got %+v, want covered = %v", got, tc.covered)
			}
			if tc.covered && (got[0].RuleID != 2 || got[0].CoveredBy != 1) {
				t.Errorf("got %+v", got[0])
			}
		})
	}
	never := model.Match{Sources: []model.Source{model.SourceChannel}, LongerThan: time.Hour}
	if got := FindUnreachable([]model.Rule{rule(1, never)}); len(got) != 1 || got[0].CoveredBy != 0 {
		t.Errorf("self-defeating rule: %+v", got)
	}
}
