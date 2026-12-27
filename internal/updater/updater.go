// Package updater keeps yt-dlp fresh without letting a bad release break downloads. It fetches new
// builds, checks their signature, tries them out, switches to them, and can go back.
//
// The container image carries one version, the floor. dlish never runs anything older. State lives
// in a small file beside the versions, so this package needs no database.
package updater

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	// keepVersions counts the current version. The floor is extra, as it lives in the image.
	keepVersions    = 3
	stateFile       = "state.json"
	temporaryPrefix = ".tmp-"
	updateTimeout   = 20 * time.Minute

	// defaultProbeURL is a film under a Creative Commons licence, online since 2014.
	defaultProbeURL = "https://www.youtube.com/watch?v=aqz-KE-bpKQ"
)

var (
	// ErrBusy means another update or pin is running.
	ErrBusy = errors.New("a yt-dlp update is already running")
	// ErrInconclusive means the new version failed its trial, but so did the current one. The
	// network is the likely cause, so nothing changed and the version may be tried again.
	ErrInconclusive = errors.New("the current yt-dlp fails the same test, so the network is probably at fault")
	// ErrNotCurrent means an update replaced the version that was to be rolled back.
	ErrNotCurrent = errors.New("yt-dlp has been updated in the meantime")
	// ErrPinned means the user chose this version, so dlish does not move away from it.
	ErrPinned = errors.New("yt-dlp is pinned to this version")
	// ErrNothingOlder means the floor is already in use.
	ErrNothingOlder = errors.New("there is no older yt-dlp to go back to")
)

// Config is what the updater needs to know. Dir, FloorBin and ProxyURL are required.
type Config struct {
	Dir      string // holds the downloaded versions; created if needed
	FloorBin string // yt-dlp executable in the image
	FFmpeg   string // as in ytdlp.Runner
	ProxyURL string // egress proxy, used by the trial of a new version
	ProbeURL string // public video for that trial; empty for a sensible default
}

// Binary is a version that can be run.
type Binary struct {
	Version string
	Path    string
}

// Status is for the settings page.
type Status struct {
	Current   string
	Floor     string
	Channel   Channel
	Pinned    bool
	Installed []string          // newest first, without the floor
	Rejected  map[string]string // version to reason
}

// installed is a downloaded version that passed its trial.
type installed struct {
	Version string  `json:"version"`
	Channel Channel `json:"channel"`
}

// state is what survives a restart.
type state struct {
	Channel   Channel           `json:"channel"`
	Current   string            `json:"current"` // empty for the floor
	Pinned    bool              `json:"pinned"`  // to Current
	Installed []installed       `json:"installed"`
	Rejected  map[string]string `json:"rejected"`
	// LimitedSince is when the public page first answered both versions of a trial with a rate limit, if
	// it has done so in every trial since.
	LimitedSince time.Time `json:"limited_since,omitzero"`
}

// use makes a version current and lists it, newest first, if it is new.
func (s *state) use(version string, channel Channel) {
	s.Current, s.LimitedSince = version, time.Time{}
	if !slices.ContainsFunc(s.Installed, func(known installed) bool { return known.Version == version }) {
		s.Installed = append(s.Installed, installed{Version: version, Channel: channel})
		slices.SortFunc(s.Installed, func(a, b installed) int { return compareVersions(b.Version, a.Version) })
	}
}

// older returns the newest usable version before the given one, or "" for the floor.
func (s *state) older(version string) string {
	for _, known := range s.Installed { // newest first
		_, rejected := s.Rejected[known.Version]
		if !rejected && compareVersions(known.Version, version) < 0 {
			return known.Version
		}
	}
	return ""
}

// Updater is safe for concurrent use. Create one with Open.
type Updater struct {
	cfg      Config
	floor    Binary
	releases releases

	mu       sync.Mutex // guards the fields below
	state    state
	changing bool           // an update or pin is running
	inUse    map[string]int // jobs running each version
}

// Open reads the saved state and removes leftovers. If the saved version is older than the floor
// or gone, the floor takes over.
func Open(ctx context.Context, cfg Config) (*Updater, error) {
	asset, err := assetForThisMachine()
	if err != nil {
		return nil, err
	}
	keys, err := newVerifier(signingKey, signingFingerprint)
	if err != nil {
		return nil, err
	}
	return open(ctx, cfg, releases{client: http.DefaultClient, baseURL: githubURL, asset: asset, keys: keys})
}

func open(ctx context.Context, cfg Config, source releases) (*Updater, error) {
	cfg.ProbeURL = cmp.Or(cfg.ProbeURL, defaultProbeURL)
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating the yt-dlp folder: %w", err)
	}
	version, err := ytdlp.Runner{Bin: cfg.FloorBin, ProxyURL: cfg.ProxyURL}.Version(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting the built-in yt-dlp: %w", err)
	}
	u := &Updater{
		cfg: cfg, floor: Binary{Version: version, Path: cfg.FloorBin}, releases: source,
		inUse: map[string]int{},
	}
	u.state = u.load()
	u.prune()
	return u, u.save(u.state)
}

// ---- Reading ----

// Use returns the version a new job should run. The files stay until release is called, whatever
// updates happen meanwhile.
func (u *Updater) Use() (bin Binary, release func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	bin = u.current()
	return bin, u.hold(bin)
}

// UsePrevious is Use for the version Rollback would go back to. It lets the caller find out whether
// a failure is the current version's fault. ok is false when there is nothing to go back to.
func (u *Updater) UsePrevious() (bin Binary, release func(), ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Pinned || u.state.Current == "" {
		return Binary{}, nil, false
	}
	bin = u.floor
	if version := u.state.older(u.state.Current); version != "" {
		bin = Binary{Version: version, Path: u.binPath(version)}
	}
	return bin, u.hold(bin), true
}

// hold keeps a version's files until the returned function is called. It needs mu.
func (u *Updater) hold(bin Binary) (release func()) {
	u.inUse[bin.Version]++
	return sync.OnceFunc(func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.inUse[bin.Version]--; u.inUse[bin.Version] == 0 {
			delete(u.inUse, bin.Version)
			u.prune()
		}
	})
}

// Status describes the versions at hand.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	status := Status{
		Current: u.current().Version, Floor: u.floor.Version,
		Channel: u.state.Channel, Pinned: u.state.Pinned, Rejected: map[string]string{},
	}
	for _, version := range u.state.Installed {
		status.Installed = append(status.Installed, version.Version)
	}
	for version, reason := range u.state.Rejected {
		status.Rejected[version] = reason
	}
	return status
}

// Latest asks GitHub for the newest version in the chosen channel.
func (u *Updater) Latest(ctx context.Context) (string, error) {
	return u.releases.latest(ctx, u.Status().Channel)
}

// current needs mu.
func (u *Updater) current() Binary {
	if u.state.Current == "" {
		return u.floor
	}
	return Binary{Version: u.state.Current, Path: u.binPath(u.state.Current)}
}

func (u *Updater) binPath(version string) string {
	return filepath.Join(u.cfg.Dir, version, strings.TrimSuffix(u.releases.asset, ".zip"))
}

// ---- Changing ----

// begin claims the right to install, and end gives it back.
func (u *Updater) begin() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.changing {
		return ErrBusy
	}
	u.changing = true
	return nil
}

func (u *Updater) end() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.changing = false
	u.prune()
}

// Update installs the newest version of the channel if it is worth having, and reports whether it
// switched. A version that fails its trial is remembered and not tried again; ErrInconclusive
// means the trial itself could not be trusted.
func (u *Updater) Update(ctx context.Context) (Binary, bool, error) {
	if err := u.begin(); err != nil {
		return Binary{}, false, err
	}
	defer u.end()
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()

	before := u.Status()
	if before.Pinned {
		return u.binary(), false, nil
	}
	version, err := u.releases.latest(ctx, before.Channel)
	if err != nil {
		return u.binary(), false, err
	}
	if !u.wants(version) {
		return u.binary(), false, nil
	}
	if err := u.install(ctx, before.Channel, version); err != nil {
		var failed *trialError
		if errors.As(err, &failed) {
			err = errors.Join(err, u.reject(version, failed.Error()))
		}
		return u.binary(), false, err
	}
	err = u.change(func(next *state) { next.use(version, before.Channel) })
	return u.binary(), err == nil, err
}

// wants decides whether the channel's newest version should replace the current one.
func (u *Updater) wants(version string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, rejected := u.state.Rejected[version]; rejected {
		return false
	}
	if compareVersions(version, u.floor.Version) <= 0 {
		return false
	}
	for _, known := range u.state.Installed {
		// Someone who moved from nightly to stable wants stable, even though it is older.
		if known.Version == u.state.Current && known.Channel != u.state.Channel {
			return version != u.state.Current
		}
	}
	return compareVersions(version, u.current().Version) > 0
}

// SetChannel chooses where Update looks. It takes effect at the next Update.
func (u *Updater) SetChannel(channel Channel) error {
	if _, known := repositories[channel]; !known {
		return fmt.Errorf("%q is not a yt-dlp channel", channel)
	}
	return u.change(func(next *state) { next.Channel = channel })
}

// Pin switches to a version and stays there, installing it from the chosen channel if needed.
// Naming a rejected version overrides the rejection.
func (u *Updater) Pin(ctx context.Context, version string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("%q is not a yt-dlp version", version)
	}
	switch order := compareVersions(version, u.floor.Version); {
	case order < 0:
		return fmt.Errorf("yt-dlp %s is older than %s, which came with dlish", version, u.floor.Version)
	case order == 0:
		return u.change(func(next *state) { next.Current, next.Pinned = "", true })
	}
	if err := u.begin(); err != nil {
		return err
	}
	defer u.end()
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	channel := u.Status().Channel
	if err := u.install(ctx, channel, version); err != nil {
		return err
	}
	return u.change(func(next *state) {
		next.use(version, channel)
		next.Pinned = true
		delete(next.Rejected, version)
	})
}

// Unpin lets Update move on again.
func (u *Updater) Unpin() error {
	return u.change(func(next *state) { next.Pinned = false })
}

// Rollback goes back from bad to the newest older version, or the floor, and never installs bad by
// itself again. If bad is not current any more it does nothing and returns ErrNotCurrent. The caller
// decides when a roll back is needed; reason is shown to the user.
func (u *Updater) Rollback(bad, reason string) (Binary, error) {
	var refused error
	err := u.change(func(next *state) {
		switch {
		case next.Pinned:
			refused = ErrPinned
			return
		case next.Current == "":
			refused = ErrNothingOlder
			return
		case next.Current != bad:
			refused = ErrNotCurrent
			return
		}
		next.Rejected[bad] = reason
		next.Current = next.older(bad)
	})
	return u.binary(), errors.Join(refused, err)
}

func (u *Updater) binary() Binary {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.current()
}

func (u *Updater) reject(version, reason string) error {
	return u.change(func(next *state) { next.Rejected[version] = reason })
}

// ---- Installing ----

// trialError is a version's own failure, as opposed to one of the network or disk.
type trialError struct {
	version string
	cause   error
}

func (e *trialError) Error() string {
	return fmt.Sprintf("yt-dlp %s failed its trial: %v", e.version, e.cause)
}
func (e *trialError) Unwrap() error { return e.cause }

// install downloads, verifies and tries a version, then puts its folder in place. The caller holds
// the right to install and records the version, in the same save that switches to it.
func (u *Updater) install(ctx context.Context, channel Channel, version string) error {
	if slices.Contains(u.Status().Installed, version) {
		return nil
	}
	staging, err := os.MkdirTemp(u.cfg.Dir, temporaryPrefix+"version-")
	if err != nil {
		return fmt.Errorf("creating a folder for yt-dlp %s: %w", version, err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := os.Chmod(staging, 0o755); err != nil {
		return fmt.Errorf("preparing the folder for yt-dlp %s: %w", version, err)
	}
	if err := u.releases.fetch(ctx, channel, version, staging); err != nil {
		return fmt.Errorf("installing yt-dlp %s: %w", version, err)
	}
	if err := u.judge(ctx, filepath.Join(staging, filepath.Base(u.binPath(version))), version); err != nil {
		return err
	}
	final := filepath.Join(u.cfg.Dir, version)
	if err := os.RemoveAll(final); err != nil { // left by a crash between this rename and the save
		return fmt.Errorf("clearing the folder of yt-dlp %s: %w", version, err)
	}
	if err := os.Rename(staging, final); err != nil {
		return fmt.Errorf("installing yt-dlp %s: %w", version, err)
	}
	return nil
}

// lastingLimit tells a rate limit that never ends from one that passes. It is a little less than the
// time between two daily checks.
const lastingLimit = 20 * time.Hour

// noteLimit records whether a trial met the rate limit, and reports whether it has lasted.
func (u *Updater) noteLimit(limited bool) (lasting bool, err error) {
	u.mu.Lock()
	since := u.state.LimitedSince
	u.mu.Unlock()
	if !limited {
		if since.IsZero() {
			return false, nil
		}
		return false, u.change(func(next *state) { next.LimitedSince = time.Time{} })
	}
	if since.IsZero() {
		return false, u.change(func(next *state) { next.LimitedSince = time.Now() })
	}
	return time.Since(since) >= lastingLimit, nil
}

// judge tries a version. If it fails, the current one takes the same test, because a trial needs a
// working network and says nothing without one. A version that passed everything else is accepted when
// both are stopped at the public page by the same outside cause, a rate limit only if it lasts. On some
// networks that never ends.
func (u *Updater) judge(ctx context.Context, bin, version string) error {
	failed := u.tryOut(ctx, bin, version)
	if failed == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("trying yt-dlp %s: %w", version, context.Cause(ctx))
	}
	current, release := u.Use()
	defer release()
	err := u.tryOut(ctx, current.Path, current.Version)
	if ctx.Err() != nil {
		return fmt.Errorf("trying yt-dlp %s: %w", version, context.Cause(ctx))
	}
	lasting, saveErr := u.noteLimit(bothLimited(failed, err))
	if saveErr != nil {
		return saveErr
	}
	if lasting || sameOutsideCause(failed, err) {
		slog.Info("accepting a yt-dlp that passed all but the public page, which the current one cannot read either",
			"version", version, "reason", failed)
		return nil
	}
	if err != nil {
		return fmt.Errorf("trying yt-dlp %s: %w (%w)", version, ErrInconclusive, err)
	}
	return &trialError{version: version, cause: failed}
}

// ---- State ----

// change edits a copy of the state, saves it, and only then makes it current. The save is a
// rename, so a crash leaves either the old version in use or the new one.
func (u *Updater) change(edit func(next *state)) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	next := u.state
	next.Installed = slices.Clone(next.Installed)
	next.Rejected = map[string]string{}
	for version, reason := range u.state.Rejected {
		next.Rejected[version] = reason
	}
	edit(&next)
	if err := u.save(next); err != nil {
		return err
	}
	u.state = next
	u.prune()
	return nil
}

func (u *Updater) save(next state) error {
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("saving the yt-dlp state: %w", err)
	}
	file, err := os.CreateTemp(u.cfg.Dir, temporaryPrefix+"state-")
	if err != nil {
		return fmt.Errorf("saving the yt-dlp state: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }() // gone already after the rename
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("saving the yt-dlp state: %w", err)
	}
	if err := os.Rename(file.Name(), filepath.Join(u.cfg.Dir, stateFile)); err != nil {
		return fmt.Errorf("saving the yt-dlp state: %w", err)
	}
	return nil
}

// load reads the state and drops versions that are gone or older than the floor. A damaged file
// means starting again from the floor, which is always safe, rather than refusing to start.
func (u *Updater) load() state {
	fresh := state{Channel: Nightly, Rejected: map[string]string{}}
	data, err := os.ReadFile(filepath.Join(u.cfg.Dir, stateFile))
	if errors.Is(err, os.ErrNotExist) {
		return fresh
	}
	saved := state{}
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if _, known := repositories[saved.Channel]; err != nil || !known {
		slog.Warn("the yt-dlp state is unreadable; starting again from the built-in version", "error", err)
		return fresh
	}
	if saved.Rejected == nil {
		saved.Rejected = fresh.Rejected
	}
	saved.Installed = slices.DeleteFunc(saved.Installed, func(known installed) bool {
		if !versionPattern.MatchString(known.Version) || compareVersions(known.Version, u.floor.Version) <= 0 {
			return true
		}
		_, err := os.Stat(u.binPath(known.Version))
		return err != nil
	})
	isCurrent := func(known installed) bool { return known.Version == saved.Current }
	if saved.Current != "" && !slices.ContainsFunc(saved.Installed, isCurrent) {
		slog.Info("the saved yt-dlp is gone or older than the built-in one", "saved", saved.Current, "using", u.floor.Version)
		saved.Current, saved.Pinned = "", false
	}
	return saved
}

// prune deletes what is no longer needed: rejected versions, all but the newest few, and the
// remains of interrupted updates. Versions in use stay. It needs mu, or an Updater not yet shared.
func (u *Updater) prune() {
	kept := 0
	if u.state.Current != "" {
		kept = 1
	}
	u.state.Installed = slices.DeleteFunc(u.state.Installed, func(known installed) bool {
		if known.Version == u.state.Current {
			return false
		}
		_, rejected := u.state.Rejected[known.Version]
		if !rejected && kept < keepVersions {
			kept++
			return false
		}
		return u.inUse[known.Version] == 0
	})
	u.removeStrays()
}

// removeStrays deletes version folders the state does not list. It touches only names this package
// creates, and waits for a quiet moment, since an update has folders that are not listed yet.
func (u *Updater) removeStrays() {
	if u.changing {
		return
	}
	entries, err := os.ReadDir(u.cfg.Dir)
	if err != nil {
		return // nothing depends on it; the next change tries again
	}
	for _, entry := range entries {
		name := entry.Name()
		listed := slices.ContainsFunc(u.state.Installed, func(known installed) bool { return known.Version == name })
		stray := versionPattern.MatchString(name) && !listed && u.inUse[name] == 0
		if stray || strings.HasPrefix(name, temporaryPrefix) {
			_ = os.RemoveAll(filepath.Join(u.cfg.Dir, name))
		}
	}
}
