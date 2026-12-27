// Checks made when a rule is saved, and warnings about rules that can never win.
package routing

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// Validate reports every problem that makes a rule unusable, joined into one error. The messages
// are meant for the person editing the rule. It does not check that the library exists.
func Validate(rule model.Rule) error {
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	match := rule.Match
	if rule.LibraryID <= 0 {
		problem("choose a library for this rule")
	}
	if len((subject{}).tests(match)) == 0 && match.LongerThan == 0 && match.ShorterThan == 0 {
		problem("add at least one condition")
	}
	for _, kind := range match.Kinds {
		if kindText[string(kind)] == "" {
			problem("%q is not a kind dlish knows", kind)
		}
	}
	for _, source := range match.Sources {
		if sourceText[string(source)] == "" {
			problem("%q is not a source dlish knows", source)
		}
	}
	for _, site := range match.Sites {
		if normaliseSite(site) == "" || strings.ContainsAny(site, "/: \t") {
			problem("write the site as a host name, such as example.com, not %q", site)
		}
	}
	if slices.ContainsFunc(match.Channels, isBlank) {
		problem("a channel needs a name or an ID")
	}
	if slices.ContainsFunc(match.Playlists, isBlank) {
		problem("a playlist needs a name or an ID")
	}
	if slices.ContainsFunc(match.URLContains, func(text string) bool { return strings.TrimSpace(text) == "" }) {
		problem("the text to find in a link cannot be empty")
	}
	if match.LongerThan < 0 || match.ShorterThan < 0 {
		problem("a length cannot be negative")
	}
	if match.LongerThan > 0 && match.ShorterThan > 0 && match.LongerThan >= match.ShorterThan {
		problem("nothing is both longer than %s and shorter than %s", formatLength(match.LongerThan), formatLength(match.ShorterThan))
	}
	return errors.Join(problems...)
}

func isBlank(id model.NamedID) bool { return id.ID == "" && strings.TrimSpace(id.Name) == "" }

// Unreachable is a rule that can never win.
type Unreachable struct {
	RuleID    int64  `json:"rule_id"`
	CoveredBy int64  `json:"covered_by,omitempty"` // the earlier rule; zero when the rule defeats itself
	Text      string `json:"text"`
}

// FindUnreachable reports rules that can never win. It handles the simple cases, one earlier rule
// covering a later one, and is silent when unsure: a wrong warning would teach people to ignore it.
func FindUnreachable(rules []model.Rule) []Unreachable {
	var found []Unreachable
	sorted := inOrder(rules)
	for i, rule := range sorted {
		if len((subject{}).tests(rule.Match)) == 0 {
			continue // Validate's business
		}
		if needsOneVideo(rule.Match) && len(rule.Match.Sources) > 0 && !slices.Contains(rule.Match.Sources, model.SourceOneOff) {
			found = append(found, Unreachable{RuleID: rule.ID,
				Text: "Never fits. Kind and length are only checked for one-off links."})
			continue
		}
		for number, earlier := range sorted[:i] {
			if covers(earlier.Match, rule.Match) {
				found = append(found, Unreachable{RuleID: rule.ID, CoveredBy: earlier.ID,
					Text: fmt.Sprintf("Never reached. Rule %d already takes everything this one would.", number+1)})
				break
			}
		}
	}
	return found
}

// covers reports whether everything later matches is certain to match earlier too: each condition
// earlier sets must be set at least as tightly by later.
func covers(earlier, later model.Match) bool {
	if len((subject{}).tests(earlier)) == 0 {
		return false // an empty rule is skipped, so it hides nothing
	}
	return within(later.Kinds, earlier.Kinds, func(a, b model.Kind) bool { return a == b }) &&
		within(later.Sources, earlier.Sources, func(a, b model.Source) bool { return a == b }) &&
		within(later.Sites, earlier.Sites, func(a, b string) bool { return normaliseSite(a) == normaliseSite(b) }) &&
		within(later.Channels, earlier.Channels, sameNamedID) &&
		within(later.Playlists, earlier.Playlists, sameNamedID) &&
		within(later.URLContains, earlier.URLContains, containsFold) &&
		(earlier.LongerThan == 0 || later.LongerThan >= earlier.LongerThan) &&
		(earlier.ShorterThan == 0 || later.ShorterThan > 0 && later.ShorterThan <= earlier.ShorterThan)
}

// within reports whether every value of inner is implied by some value of outer. An unset outer
// accepts everything; an unset inner is only accepted by an unset outer.
func within[T any](inner, outer []T, implies func(inner, outer T) bool) bool {
	if len(outer) == 0 {
		return true
	}
	return len(inner) > 0 && !slices.ContainsFunc(inner, func(value T) bool {
		return !slices.ContainsFunc(outer, func(candidate T) bool { return implies(value, candidate) })
	})
}

// sameNamedID compares as Evaluate does. A name and an ID are never assumed to be the same
// channel, because channels can be renamed.
func sameNamedID(a, b model.NamedID) bool {
	if a.ID != "" || b.ID != "" {
		return a.ID == b.ID
	}
	return strings.EqualFold(strings.TrimSpace(a.Name), strings.TrimSpace(b.Name))
}
