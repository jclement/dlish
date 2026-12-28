// Libraries, rules and profiles: what someone arranges once. Every change is exported to a file.
package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/routing"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// maxName is generous for a name and keeps the interface from breaking.
const maxName = 100

// setupChanged follows every successful change here.
func (s *Server) setupChanged(ctx context.Context) {
	s.writeExport(ctx)
	s.Queue.Changes.Status()
}

// remove answers a DELETE.
func (s *Server) remove(r *http.Request, remove func(context.Context, int64) error, inUse string) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := remove(r.Context(), id); errors.Is(err, store.ErrInUse) {
		return nil, conflict(inUse)
	} else if err != nil {
		return nil, err
	}
	s.setupChanged(r.Context())
	return nil, nil
}

func checkName(name string) error {
	if name == "" || len([]rune(name)) > maxName {
		return invalid("Give it a name of at most 100 letters.")
	}
	return nil
}

// ---- Libraries ----

func (s *Server) getLibraries(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.showLibraries(r.Context())
}

func (s *Server) showLibraries(ctx context.Context) ([]Library, error) {
	libraries, err := s.Store.ListLibraries(ctx)
	if err != nil {
		return nil, err
	}
	totals, err := s.Store.TotalsByLibrary(ctx)
	if err != nil {
		return nil, err
	}
	shown := []Library{}
	for _, library := range libraries {
		held := totals[library.ID]
		shown = append(shown, Library{
			ID: library.ID, Name: library.Name, Path: library.Path, Layout: library.Layout, Template: library.Template,
			ProfileID: library.ProfileID, JellyfinPath: library.JellyfinPath, IsDefault: library.IsDefault,
			ItemCount: held.Items, SizeBytes: held.Bytes,
		})
	}
	return shown, nil
}

// readLibrary reads and checks a library from a request. Its counts and default flag are ignored.
func (s *Server) readLibrary(r *http.Request) (model.Library, error) {
	given, err := decode[Library](r)
	if err != nil {
		return model.Library{}, err
	}
	library := model.Library{
		Name: strings.TrimSpace(given.Name), Path: strings.TrimSpace(given.Path), Layout: given.Layout,
		Template: strings.TrimSpace(given.Template), ProfileID: given.ProfileID, JellyfinPath: strings.TrimSpace(given.JellyfinPath),
	}
	if err := checkName(library.Name); err != nil {
		return library, err
	}
	if !filepath.IsAbs(library.Path) || filepath.Clean(library.Path) == "/" {
		return library, invalid("The folder must be a full path, such as /media/videos.")
	}
	library.Path = filepath.Clean(library.Path)
	layouts := []model.Layout{model.LayoutShow, model.LayoutVideo, model.LayoutMusicVideo, model.LayoutMusic, model.LayoutPlain}
	if !slices.Contains(layouts, library.Layout) {
		return library, invalid("Choose what kind of library this is.")
	}
	if err := filing.ValidateTemplate(library.Layout, library.Template); err != nil {
		return library, invalid(sentences(err))
	}
	if _, err := s.Store.GetProfile(r.Context(), library.ProfileID); errors.Is(err, store.ErrNotFound) {
		return library, invalid("Choose a quality for this library.")
	} else if err != nil {
		return library, err
	}
	return library, nil
}

func (s *Server) postLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	library, err := s.readLibrary(r)
	if err != nil {
		return nil, err
	}
	if err := openLibraryFolder(library.Path); err != nil {
		return nil, err
	}
	if library, err = s.Store.CreateLibrary(r.Context(), library); err != nil {
		return nil, err
	}
	return s.libraryChanged(r.Context(), library.ID)
}

func (s *Server) putLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	library, err := s.readLibrary(r)
	if err != nil {
		return nil, err
	}
	before, err := s.Store.GetLibrary(r.Context(), id)
	if err != nil {
		return nil, err
	}
	library.ID = id
	if library.Path != before.Path {
		if busy, err := s.Store.LibraryBusy(r.Context(), id); err != nil {
			return nil, err
		} else if busy {
			return nil, conflict("Downloads are still on their way to this library. Let them finish or cancel them, then change its folder.")
		}
		if err := openLibraryFolder(library.Path); err != nil {
			return nil, err
		}
	}
	if err := s.Store.UpdateLibrary(r.Context(), library); err != nil {
		return nil, err
	}
	return s.libraryChanged(r.Context(), id)
}

// openLibraryFolder marks a folder someone just chose as a library, and proves dlish can use it.
func openLibraryFolder(path string) error {
	err := filing.InitLibrary(path)
	if err == nil {
		err = filing.CheckLibrary(path)
	}
	if err != nil {
		return invalid(sentences(err))
	}
	return nil
}

func (s *Server) libraryChanged(ctx context.Context, id int64) (any, error) {
	ctx = context.WithoutCancel(ctx)
	s.Queue.CheckLibraries(ctx, true)
	s.setupChanged(ctx)
	libraries, err := s.showLibraries(ctx)
	if err != nil {
		return nil, err
	}
	for _, library := range libraries {
		if library.ID == id {
			return library, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) deleteLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.remove(r, s.Store.DeleteLibrary,
		"A rule, a subscription, a video or a download still uses this library. Change those first.")
}

func (s *Server) postDefaultLibrary(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err := s.Store.SetDefaultLibrary(r.Context(), id); err != nil {
		return nil, err
	}
	s.setupChanged(r.Context())
	return s.showLibraries(r.Context())
}

// ---- Rules ----

func (s *Server) getRules(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.showRules(r.Context())
}

func (s *Server) showRules(ctx context.Context) ([]Rule, error) {
	rules, err := s.Store.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	why := map[int64]string{}
	for _, unreachable := range routing.FindUnreachable(rules) {
		why[unreachable.RuleID] = unreachable.Text
	}
	shown := []Rule{}
	for _, rule := range rules {
		match := rule.Match
		shown = append(shown, Rule{ID: rule.ID, LibraryID: rule.LibraryID, UnreachableBecause: why[rule.ID], Match: Match{
			Kinds: match.Kinds, Sources: match.Sources, Sites: match.Sites, Channels: match.Channels, Playlists: match.Playlists,
			URLContains: match.URLContains, LongerThanSeconds: int64(match.LongerThan.Seconds()),
			ShorterThanSeconds: int64(match.ShorterThan.Seconds()),
		}})
	}
	return shown, nil
}

func (s *Server) readRule(r *http.Request) (model.Rule, error) {
	given, err := decode[Rule](r)
	if err != nil {
		return model.Rule{}, err
	}
	const longest = int64(1<<63-1) / int64(time.Second)
	match := given.Match
	if match.LongerThanSeconds < 0 || match.ShorterThanSeconds < 0 ||
		match.LongerThanSeconds > longest || match.ShorterThanSeconds > longest {
		return model.Rule{}, invalid("A length must be a number of seconds from 0.")
	}
	rule := model.Rule{LibraryID: given.LibraryID, Match: model.Match{
		Kinds: match.Kinds, Sources: match.Sources, Sites: match.Sites, Channels: match.Channels, Playlists: match.Playlists,
		URLContains: match.URLContains, LongerThan: time.Duration(match.LongerThanSeconds) * time.Second,
		ShorterThan: time.Duration(match.ShorterThanSeconds) * time.Second,
	}}
	if err := routing.Validate(rule); err != nil {
		return rule, invalid(sentences(err))
	}
	if _, err := s.Store.GetLibrary(r.Context(), rule.LibraryID); errors.Is(err, store.ErrNotFound) {
		return rule, invalid("That library does not exist any more. Choose another one.")
	} else if err != nil {
		return rule, err
	}
	return rule, nil
}

func (s *Server) postRule(_ http.ResponseWriter, r *http.Request) (any, error) {
	rule, err := s.readRule(r)
	if err != nil {
		return nil, err
	}
	if rule, err = s.Store.CreateRule(r.Context(), rule); err != nil {
		return nil, err
	}
	return s.ruleChanged(r.Context(), rule.ID)
}

func (s *Server) putRule(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	rule, err := s.readRule(r)
	if err != nil {
		return nil, err
	}
	rule.ID = id
	if err := s.Store.UpdateRule(r.Context(), rule); err != nil {
		return nil, err
	}
	return s.ruleChanged(r.Context(), id)
}

func (s *Server) ruleChanged(ctx context.Context, id int64) (any, error) {
	s.setupChanged(ctx)
	rules, err := s.showRules(ctx)
	if err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if rule.ID == id {
			return rule, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) putRuleOrder(_ http.ResponseWriter, r *http.Request) (any, error) {
	order, err := decode[RuleOrder](r)
	if err != nil {
		return nil, err
	}
	if err := s.Store.ReorderRules(r.Context(), order.IDs); err != nil {
		return nil, err
	}
	s.setupChanged(r.Context())
	return s.showRules(r.Context())
}

func (s *Server) deleteRule(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.remove(r, s.Store.DeleteRule, "This rule is still in use.")
}

// ---- Profiles ----

func (s *Server) getProfiles(_ http.ResponseWriter, r *http.Request) (any, error) {
	profiles, err := s.Store.ListProfiles(r.Context())
	if err != nil {
		return nil, err
	}
	shown := []Profile{}
	for _, profile := range profiles {
		shown = append(shown, showProfile(profile))
	}
	return shown, nil
}

func showProfile(profile model.Profile) Profile {
	return Profile{ID: profile.ID, Name: profile.Name, AudioOnly: profile.AudioOnly, MaxHeight: profile.MaxHeight,
		SubLangs: orEmpty(profile.SubLangs), AutoSubs: profile.AutoSubs, SponsorBlock: profile.SponsorBlock,
		ExtraArgs: orEmpty(profile.ExtraArgs)}
}

func readProfile(r *http.Request) (model.Profile, error) {
	given, err := decode[Profile](r)
	if err != nil {
		return model.Profile{}, err
	}
	profile := model.Profile{Name: strings.TrimSpace(given.Name), AudioOnly: given.AudioOnly, MaxHeight: given.MaxHeight,
		SubLangs: given.SubLangs, AutoSubs: given.AutoSubs, SponsorBlock: given.SponsorBlock, ExtraArgs: given.ExtraArgs}
	if err := checkName(profile.Name); err != nil {
		return profile, err
	}
	if err := ytdlp.ValidateProfile(profile); err != nil {
		return profile, invalid(sentences(err))
	}
	return profile, nil
}

func (s *Server) postProfile(_ http.ResponseWriter, r *http.Request) (any, error) {
	profile, err := readProfile(r)
	if err != nil {
		return nil, err
	}
	if profile, err = s.Store.CreateProfile(r.Context(), profile); err != nil {
		return nil, err
	}
	s.setupChanged(r.Context())
	return showProfile(profile), nil
}

func (s *Server) putProfile(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	profile, err := readProfile(r)
	if err != nil {
		return nil, err
	}
	profile.ID = id
	if err := s.Store.UpdateProfile(r.Context(), profile); err != nil {
		return nil, err
	}
	s.setupChanged(r.Context())
	return showProfile(profile), nil
}

func (s *Server) deleteProfile(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.remove(r, s.Store.DeleteProfile, "A library or a download still uses this quality. Choose another one there first.")
}
