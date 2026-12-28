// libraries.yaml: what someone set up, in a form they can read, keep in Git, and rebuild from.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const exportFile = "libraries.yaml"

// exporter keeps two changes at once from writing an older state last.
type exporter struct{ mu sync.Mutex }

// writeExport writes the export. The change that caused it is already saved, so a failure is only
// logged.
func (s *Server) writeExport(ctx context.Context) {
	ctx = context.WithoutCancel(ctx) // a browser that leaves must not stop it halfway
	s.export.mu.Lock()
	defer s.export.mu.Unlock()
	content, err := exportSetup(ctx, s.Store)
	if err == nil {
		err = writeFile(filepath.Join(s.ConfigDir, exportFile), []byte(content), 0o644)
	}
	if err != nil {
		slog.Error("exporting libraries and rules", "error", err)
	}
}

func exportSetup(ctx context.Context, from *store.Store) (string, error) {
	profiles, err := from.ListProfiles(ctx)
	if err != nil {
		return "", err
	}
	libraries, err := from.ListLibraries(ctx)
	if err != nil {
		return "", err
	}
	rules, err := from.ListRules(ctx)
	if err != nil {
		return "", err
	}
	profileNames, libraryNames := map[int64]string{}, map[int64]string{}
	out := &yaml{}
	out.line("# Written by dlish after every change. Editing it changes nothing.")
	out.line("profiles:")
	for _, profile := range profiles {
		profileNames[profile.ID] = profile.Name
		exportProfile(out, profile)
	}
	out.line("libraries:")
	for _, library := range libraries {
		libraryNames[library.ID] = library.Name
		out.item("name", library.Name)
		out.text("path", library.Path)
		out.text("layout", string(library.Layout))
		out.text("template", library.Template)
		out.text("profile", profileNames[library.ProfileID])
		out.text("jellyfin_path", library.JellyfinPath)
		out.flag("default", library.IsDefault)
	}
	out.line("rules: # the first that fits wins")
	for _, rule := range rules {
		out.item("library", libraryNames[rule.LibraryID])
		exportMatch(out, rule.Match)
	}
	if err := exportShows(ctx, from, out, libraryNames, profileNames); err != nil {
		return "", err
	}
	return out.String(), nil
}

// exportShows writes the subscriptions, and which videos not to fetch again.
func exportShows(ctx context.Context, from *store.Store, out *yaml, libraries, profiles map[int64]string) error {
	shows, err := from.ListSubscriptions(ctx)
	if err != nil {
		return err
	}
	tombstones, err := from.ListTombstones(ctx)
	if err != nil {
		return err
	}
	out.line("subscriptions:")
	for _, show := range shows {
		out.item("url", show.Listing.URL)
		out.text("title", show.Listing.Title)
		out.text("library", libraries[show.LibraryID])
		out.text("profile", profiles[show.ProfileID])
		out.flag("paused", show.Paused)
		out.flag("skip_shorts", show.Skip.Shorts)
		out.flag("skip_replays", show.Skip.Replays)
		out.flag("skip_members_only", show.Skip.MembersOnly)
		out.list("skip_words", show.Skip.Words)
		out.number("skip_shorter_than_seconds", int64(show.Skip.ShorterThan/time.Second))
		out.number("skip_longer_than_seconds", int64(show.Skip.LongerThan/time.Second))
		out.number("keep_last", int64(show.Keep.Last))
		out.number("keep_days", int64(show.Keep.Days))
		out.flag("delete_unwatched", show.Keep.Unwatched)
	}
	out.line("tombstones: # deleted or skipped, and not fetched again")
	for _, one := range tombstones {
		out.item("extractor", one.Extractor)
		out.text("id", one.VideoID)
		out.text("title", one.Title)
		out.text("state", string(one.State))
	}
	return nil
}

func exportProfile(out *yaml, profile model.Profile) {
	out.item("name", profile.Name)
	out.flag("audio_only", profile.AudioOnly)
	out.number("max_height", int64(profile.MaxHeight))
	out.list("sub_langs", profile.SubLangs)
	out.flag("auto_subs", profile.AutoSubs)
	out.flag("sponsorblock", profile.SponsorBlock)
	out.list("extra_args", profile.ExtraArgs)
}

func exportMatch(out *yaml, match model.Match) {
	out.list("kinds", asStrings(match.Kinds))
	out.list("sources", asStrings(match.Sources))
	out.list("sites", match.Sites)
	out.named("channels", match.Channels)
	out.named("playlists", match.Playlists)
	out.list("url_contains", match.URLContains)
	out.number("longer_than_seconds", int64(match.LongerThan/time.Second))
	out.number("shorter_than_seconds", int64(match.ShorterThan/time.Second))
}

func asStrings[T ~string](values []T) []string {
	texts := make([]string, len(values))
	for i, value := range values {
		texts[i] = string(value)
	}
	return texts
}

// yaml writes the small part of YAML needed here: a list of flat entries. Every text is quoted, so
// no title can be mistaken for syntax. Empty values are left out.
type yaml struct{ strings.Builder }

func (y *yaml) line(text string)            { y.WriteString(text + "\n") }
func (y *yaml) item(name, value string)     { y.line("  - " + name + ": " + quote(value)) }
func (y *yaml) entry(name, value string)    { y.line("    " + name + ": " + value) }
func (y *yaml) number(name string, n int64) { y.unless(n == 0, name, strconv.FormatInt(n, 10)) }
func (y *yaml) flag(name string, on bool)   { y.unless(!on, name, "true") }
func (y *yaml) text(name, value string)     { y.unless(value == "", name, quote(value)) }

func (y *yaml) unless(empty bool, name, value string) {
	if !empty {
		y.entry(name, value)
	}
}

func (y *yaml) list(name string, values []string) {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quote(value)
	}
	y.unless(len(values) == 0, name, "["+strings.Join(quoted, ", ")+"]")
}

func (y *yaml) named(name string, values []model.NamedID) {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "{name: " + quote(value.Name) + "}"
		if value.ID != "" {
			quoted[i] = fmt.Sprintf("{name: %s, id: %s}", quote(value.Name), quote(value.ID))
		}
	}
	y.unless(len(values) == 0, name, "["+strings.Join(quoted, ", ")+"]")
}

// quote writes a double-quoted YAML string. Go's escapes are a subset of YAML's except \x7f, which
// both read alike.
func quote(text string) string { return strconv.Quote(text) }
