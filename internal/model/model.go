// Package model holds the types every other package shares. It has no logic beyond small
// helpers and imports nothing from dlish, so any package may depend on it.
package model

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"
)

// ---- What a link is ----

// Kind says what sort of media an item is. Rules can match on it.
type Kind string

const (
	KindVideo Kind = "video"
	KindLive  Kind = "live"
	KindAudio Kind = "audio"
)

// Source says how an item reached dlish. Rules can match on it.
type Source string

const (
	SourceOneOff   Source = "one_off"
	SourceChannel  Source = "channel"
	SourcePlaylist Source = "playlist"
)

// LiveStatus follows yt-dlp's live_status values.
type LiveStatus string

const (
	LiveNone     LiveStatus = "not_live"
	LiveUpcoming LiveStatus = "is_upcoming"
	LiveNow      LiveStatus = "is_live"
	LiveWas      LiveStatus = "was_live"
	LivePost     LiveStatus = "post_live"
)

// Media is everything dlish knows about one video or track. It comes from a yt-dlp probe and is
// enough to route, name and describe the item.
type Media struct {
	Extractor   string // yt-dlp extractor_key in lower case, such as "youtube"
	ID          string // unique within Extractor
	URL         string // canonical web page
	Site        string // host without "www.", such as "youtube.com"
	Title       string
	Description string
	Channel     string
	ChannelID   string
	ChannelURL  string
	Artist      string
	Album       string
	Track       string
	TrackNumber int
	// Season and Episode are the site's own numbers; zero when it gives none.
	Season, Episode int
	// IsSpecial is set when the site puts it in season 0, which is where specials go. Season is zero then.
	IsSpecial   bool
	Tags        []string
	Duration    time.Duration // zero when unknown, as for a live stream
	PublishedAt time.Time     // UTC; zero when the site gives no date
	Kind        Kind
	LiveStatus  LiveStatus
	StartsAt    time.Time // announced or actual stream start
	Thumbnail   string
	SizeBytes   int64 // estimate; zero when unknown
	IsShort     bool  // one of YouTube's Shorts
	// IsMembersOnly is set for a video only paying members may watch, whether or not dlish may.
	IsMembersOnly bool
	Partial       bool       // a gap was found in the recording
	Recording     *Recording `json:",omitempty"`
	// AudioExt is the file type an audio-only download would have, such as "opus". Empty when unknown.
	AudioExt string
}

// Listing is a playlist or channel found by a probe.
type Listing struct {
	Extractor string
	ID        string
	URL       string
	Site      string
	Title     string
	Channel   string
	ChannelID string
	Source    Source // SourceChannel or SourcePlaylist
	Thumbnail string
	// Poster and Fanart are a channel's own pictures. Empty when the site gives none.
	Poster, Fanart string
	Entries        []ListingEntry
}

// ListingEntry is one row of a flat listing. Sites often omit everything but ID, URL and Title.
type ListingEntry struct {
	Extractor string
	ID        string
	URL       string
	Title     string
	Duration  time.Duration
	Thumbnail string
	// PublishedAt is zero when the listing gives no date. IsRough marks one worked out from words such
	// as "2 months ago": the video is at least that old, but may be up to a month or a year older.
	PublishedAt time.Time
	IsRough     bool
	// Season, Episode and IsSpecial are as in Media.
	Season, Episode int
	IsSpecial       bool
	// IsShort, LiveStatus and IsMembersOnly are as in Media. A listing often does not say.
	IsShort       bool
	LiveStatus    LiveStatus
	IsMembersOnly bool
	// Tab tells apart the lists a channel is made of, such as its videos and its streams.
	Tab int
}

// Key is what tells the entries of listings apart.
func (e ListingEntry) Key() string { return e.Extractor + " " + e.ID }

// SourceID is what tells listings of one extractor apart: the site's ID, or the address without one.
func (l Listing) SourceID() string { return cmp.Or(l.ID, l.URL) }

// Probe is the answer to "what is this link?". Exactly one field is set.
type Probe struct {
	Media   *Media
	Listing *Listing
}

// ---- Where it goes ----

// Layout decides folder shape, filename template and sidecars. See docs/design/02.
type Layout string

const (
	LayoutShow       Layout = "show"
	LayoutVideo      Layout = "video"
	LayoutMusicVideo Layout = "music_video"
	LayoutMusic      Layout = "music"
	LayoutPlain      Layout = "plain"
)

// Library is a named destination.
type Library struct {
	ID           int64
	Name         string
	Path         string // absolute path inside the container
	Layout       Layout
	Template     string // empty means the layout's default
	ProfileID    int64
	JellyfinPath string // the same folder as Jellyfin sees it; empty means identical
	IsDefault    bool   // exactly one library is the default, and it cannot be deleted
}

// Profile is a quality choice.
type Profile struct {
	ID           int64
	Name         string
	AudioOnly    bool
	MaxHeight    int      // zero means best available
	SubLangs     []string // subtitle languages to fetch
	AutoSubs     bool     // also fetch machine-made subtitles
	SponsorBlock bool     // mark sponsor segments as chapters; never cut
	ExtraArgs    []string // allowlisted yt-dlp options only
}

// Rule sends matching media to a library. Set conditions must all match; several values in one
// condition mean "any of". A rule with no conditions is invalid.
type Rule struct {
	ID        int64
	Position  int // lower is checked first
	LibraryID int64
	Match     Match
}

// Match holds a rule's conditions. Zero values are not checked.
type Match struct {
	Kinds       []Kind        `json:"kinds,omitempty"`
	Sources     []Source      `json:"sources,omitempty"`
	Sites       []string      `json:"sites,omitempty"`
	Channels    []NamedID     `json:"channels,omitempty"`
	Playlists   []NamedID     `json:"playlists,omitempty"`
	URLContains []string      `json:"url_contains,omitempty"`
	LongerThan  time.Duration `json:"longer_than,omitempty"`
	ShorterThan time.Duration `json:"shorter_than,omitempty"`
}

// NamedID matches by ID when it has one and otherwise by name, ignoring case. The name is kept
// for display.
type NamedID struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

// ---- What dlish is doing ----

// ItemState is the life of an item. Missing and deleted items are never fetched again unless
// someone asks.
type ItemState string

const (
	ItemWanted  ItemState = "wanted"
	ItemHave    ItemState = "have"
	ItemMissing ItemState = "missing" // vanished from disk
	ItemDeleted ItemState = "deleted" // removed on purpose
	ItemIgnored ItemState = "ignored"
)

// JobState is the life of a download.
type JobState string

const (
	JobQueued    JobState = "queued"
	JobRunning   JobState = "running"
	JobWaiting   JobState = "waiting" // for a retry time or a stream to start
	JobNeedsUser JobState = "needs_user"
	JobDone      JobState = "done"
	JobCancelled JobState = "cancelled"
)

// ErrorClass says what a failure means and so what to do next. See docs/design/01, section 3.
type ErrorClass string

const (
	ErrNetwork     ErrorClass = "network"
	ErrRateLimited ErrorClass = "rate_limited"
	ErrNeedsLogin  ErrorClass = "needs_login"
	ErrMembersOnly ErrorClass = "members_only"
	ErrUnavailable ErrorClass = "unavailable" // private, removed or geo-blocked
	ErrNotLiveYet  ErrorClass = "not_live_yet"
	ErrExtractor   ErrorClass = "extractor" // yt-dlp may be out of date
	ErrDiskFull    ErrorClass = "disk_full"
	ErrUnsupported ErrorClass = "unsupported" // not a video link
	ErrBlocked     ErrorClass = "blocked"     // refused by dlish's own network rules
	ErrCancelled   ErrorClass = "cancelled"
	ErrUnknown     ErrorClass = "unknown"
)

// Progress is one update from a running download.
type Progress struct {
	Stage      string // "download", "merge" or "file"
	File       string // what is being fetched; it changes when the audio follows the video
	Downloaded int64
	Total      int64   // zero when unknown
	Speed      float64 // bytes per second
	ETA        time.Duration
}

// VideoID is what tells a site's videos apart. It is yt-dlp's ID, except for plain links, for which
// that is only the last part of the address: every site's "video.mp4" would be the same video. Those
// get a hash of their page's address as well. Lists need the same.
func VideoID(extractor, id, page string) string {
	if !strings.EqualFold(extractor, "generic") {
		return id
	}
	if address, err := url.Parse(page); err == nil {
		page = address.String() // one spelling, wherever the address was read from
	}
	sum := sha256.Sum256([]byte(page))
	return id + "-" + hex.EncodeToString(sum[:4])
}

// Recording survives a restart with the rest of the item's metadata.
type Recording struct {
	Site                string
	Until, Scheduled    time.Time
	LocalSince          time.Time // first consecutive failure on the library disk
	HasParts            bool      // holds the recording slot across retries
	LastOdd, GoneSince  time.Time
	OddFor              time.Duration
	OddCount, GoneCount int
	Late, Finish        bool
	Stalled             [2]Fragment
}

// Fragment counts consecutive interruptions at the same track position.
type Fragment struct {
	Index int64
	Since time.Time
	Tries int
}
