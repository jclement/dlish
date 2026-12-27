// Package routing decides which library something belongs in, and says why. It is pure: rules and
// facts go in, a decision with a verdict for every rule comes out. The interface shows those
// verdicts beside the rules, so a wrong destination can always be explained.
package routing

import (
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Outcome is what happened to one rule.
type Outcome string

const (
	Fits       Outcome = "fits"        // every condition matched; this rule won
	No         Outcome = "no"          // a condition failed
	Skipped    Outcome = "skipped"     // the rule cannot be applied here
	NotReached Outcome = "not_reached" // an earlier rule won
)

// Condition names one part of a rule.
type Condition string

const (
	ConditionKind        Condition = "kind"
	ConditionSource      Condition = "source"
	ConditionSite        Condition = "site"
	ConditionChannel     Condition = "channel"
	ConditionPlaylist    Condition = "playlist"
	ConditionURL         Condition = "url"
	ConditionLongerThan  Condition = "longer_than"
	ConditionShorterThan Condition = "shorter_than"
)

// Fact is one condition compared with what the link actually is.
type Fact struct {
	Condition Condition `json:"condition"`
	Wanted    []string  `json:"wanted"`           // the rule's values, for display
	Actual    string    `json:"actual,omitempty"` // empty when the site did not say
}

// Verdict is the result for one rule.
type Verdict struct {
	RuleID    int64   `json:"rule_id"`
	LibraryID int64   `json:"library_id"`
	Outcome   Outcome `json:"outcome"`
	Matched   []Fact  `json:"matched,omitempty"` // conditions that matched before any failure
	Failed    *Fact   `json:"failed,omitempty"`  // set only when Outcome is No
	Text      string  `json:"text"`
}

// Decision is where something goes. RuleID is zero when no rule fitted and the default was used.
type Decision struct {
	LibraryID int64     `json:"library_id"`
	RuleID    int64     `json:"rule_id,omitempty"`
	Verdicts  []Verdict `json:"verdicts"` // one per rule, in the order they were checked
	Text      string    `json:"text"`
}

// Evaluate checks rules by position and returns the first that fits, else the default library.
//
// Pass a nil media to route a channel or playlist as a whole. Kind and duration describe one
// video, so rules that use them are skipped unless source is SourceOneOff: a series must not
// scatter because one episode is long. playlist is nil for a link that is not part of a listing.
func Evaluate(media *model.Media, source model.Source, playlist *model.Listing, rules []model.Rule, defaultLibraryID int64) Decision {
	decision := Decision{
		LibraryID: defaultLibraryID,
		Verdicts:  make([]Verdict, 0, len(rules)),
		Text:      "No rule fits, so it goes to the default library.",
	}
	link := subject{media: media, source: source, listing: playlist}
	for _, rule := range inOrder(rules) {
		if decision.RuleID != 0 {
			decision.Verdicts = append(decision.Verdicts, Verdict{
				RuleID: rule.ID, LibraryID: rule.LibraryID, Outcome: NotReached, Text: "Not reached.",
			})
			continue
		}
		verdict := link.check(rule)
		if verdict.Outcome == Fits {
			decision.LibraryID, decision.RuleID, decision.Text = rule.LibraryID, rule.ID, verdict.Text
		}
		decision.Verdicts = append(decision.Verdicts, verdict)
	}
	return decision
}

// inOrder returns a copy sorted by position. Ties keep the caller's order.
func inOrder(rules []model.Rule) []model.Rule {
	sorted := slices.Clone(rules)
	slices.SortStableFunc(sorted, func(a, b model.Rule) int { return a.Position - b.Position })
	return sorted
}

// ---- Facts about a link ----

// subject is whatever is being routed: one video, or a listing as a whole.
type subject struct {
	media   *model.Media
	source  model.Source
	listing *model.Listing
}

func (s subject) check(rule model.Rule) Verdict {
	verdict := Verdict{RuleID: rule.ID, LibraryID: rule.LibraryID}
	tests := s.tests(rule.Match)
	switch {
	case len(tests) == 0:
		// Matching everything would silently take over the archive, so an empty rule does nothing.
		verdict.Outcome, verdict.Text = Skipped, "Skipped. This rule has no conditions."
		return verdict
	case needsOneVideo(rule.Match) && (s.media == nil || s.source != model.SourceOneOff):
		verdict.Outcome = Skipped
		verdict.Text = "Skipped. Kind and length are only checked for single videos, and a channel or playlist is filed as a whole."
		return verdict
	}
	for _, test := range tests {
		if !test.ok {
			verdict.Outcome, verdict.Failed = No, &test.fact
			verdict.Text = "No. " + capitalise(describe(test.fact)) + "."
			return verdict
		}
		verdict.Matched = append(verdict.Matched, test.fact)
	}
	verdict.Outcome, verdict.Text = Fits, "Fits: "+describeAll(verdict.Matched)+"."
	return verdict
}

func needsOneVideo(match model.Match) bool {
	return len(match.Kinds) > 0 || match.LongerThan > 0 || match.ShorterThan > 0
}

type test struct {
	fact Fact
	ok   bool
}

// tests compares every condition the rule sets, in the order the interface shows them.
func (s subject) tests(match model.Match) []test {
	var tests []test
	add := func(condition Condition, wanted []string, actual string, ok bool) {
		tests = append(tests, test{Fact{condition, wanted, actual}, ok})
	}
	if len(match.Kinds) > 0 {
		kind := s.kind()
		add(ConditionKind, toStrings(match.Kinds), string(kind), slices.Contains(match.Kinds, kind))
	}
	if len(match.Sources) > 0 {
		add(ConditionSource, toStrings(match.Sources), string(s.source), slices.Contains(match.Sources, s.source))
	}
	if len(match.Sites) > 0 {
		site := s.site()
		add(ConditionSite, match.Sites, site, slices.ContainsFunc(match.Sites, func(wanted string) bool {
			return site != "" && normaliseSite(wanted) == site
		}))
	}
	if len(match.Channels) > 0 {
		id, name := s.channel()
		add(ConditionChannel, names(match.Channels), firstOf(name, id), matchesAny(match.Channels, id, name))
	}
	if len(match.Playlists) > 0 {
		id, name := s.playlist()
		add(ConditionPlaylist, names(match.Playlists), firstOf(name, id), matchesAny(match.Playlists, id, name))
	}
	if len(match.URLContains) > 0 {
		url := s.url()
		add(ConditionURL, match.URLContains, url, slices.ContainsFunc(match.URLContains, func(wanted string) bool {
			return containsFold(url, wanted)
		}))
	}
	length := s.duration()
	if match.LongerThan > 0 {
		add(ConditionLongerThan, []string{formatLength(match.LongerThan)}, formatLength(length), length > match.LongerThan)
	}
	if match.ShorterThan > 0 {
		add(ConditionShorterThan, []string{formatLength(match.ShorterThan)}, formatLength(length),
			length > 0 && length < match.ShorterThan)
	}
	return tests
}

func (s subject) kind() model.Kind {
	if s.media == nil {
		return ""
	}
	return s.media.Kind
}

func (s subject) duration() time.Duration {
	if s.media == nil {
		return 0
	}
	return s.media.Duration
}

func (s subject) site() string {
	if s.media != nil {
		return normaliseSite(s.media.Site)
	}
	if s.listing != nil {
		return normaliseSite(s.listing.Site)
	}
	return ""
}

func (s subject) url() string {
	if s.media != nil {
		return s.media.URL
	}
	if s.listing != nil {
		return s.listing.URL
	}
	return ""
}

// channel prefers the video's own channel: a playlist may hold videos from many.
func (s subject) channel() (id, name string) {
	if s.media != nil {
		return s.media.ChannelID, s.media.Channel
	}
	if s.listing != nil {
		return s.listing.ChannelID, s.listing.Channel
	}
	return "", ""
}

func (s subject) playlist() (id, name string) {
	if s.listing == nil || s.listing.Source != model.SourcePlaylist {
		return "", ""
	}
	return s.listing.ID, s.listing.Title
}

// ---- Comparing ----

func matchesAny(wanted []model.NamedID, id, name string) bool {
	return slices.ContainsFunc(wanted, func(w model.NamedID) bool {
		if w.ID != "" {
			return w.ID == id
		}
		return name != "" && strings.EqualFold(strings.TrimSpace(w.Name), strings.TrimSpace(name))
	})
}

func normaliseSite(site string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(site)), "www.")
}

func containsFold(text, part string) bool {
	return part != "" && strings.Contains(strings.ToLower(text), strings.ToLower(part))
}

func names(ids []model.NamedID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = firstOf(id.Name, id.ID)
	}
	return out
}

func toStrings[T ~string](values []T) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	return out
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
