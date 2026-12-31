// Package api serves the HTTP interface and the embedded web app.
//
// This file is the contract with the web app: the TypeScript types are generated from it with
// `mise run gen`. Routes are listed in docs/api.md. Times are RFC 3339 in UTC, durations are whole
// seconds, and lists are never null.
package api

import (
	"time"

	"github.com/jclement/dlish/internal/model"
)

// ---- Envelope ----

// Error is the body of every failed request, inside {"error": ...}. Message is written for the
// person using dlish and is shown as it is.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Class is set when a link could not be looked up, so the page can offer the right action.
	Class model.ErrorClass `json:"class,omitempty"`
	// Detail is yt-dlp's own text, folded away in the interface.
	Detail string `json:"detail,omitempty"`
	// Keep is set if a change was refused because it would delete videos nobody agreed to: what it comes to now.
	Keep *KeepPreview `json:"keep,omitempty"`
	Move *MovePlan    `json:"move,omitempty"`
	// Delete is set if a deletion was refused because it would not do what the person was shown: what it comes to now.
	Delete *DeletePlan `json:"delete,omitempty"`
}

// Meta comes beside "data" in answers that have pages: {"data": [...], "meta": {...}}.
type Meta struct {
	Total   int `json:"total"` // on all pages
	Page    int `json:"page"`  // from 1
	PerPage int `json:"per_page"`
}

// Health is the answer of the one route that monitoring tools use.
type Health struct {
	Status  string `json:"status"` // always "ok"
	Version string `json:"version"`
}

// ---- Session ----

// Session tells the web app which of its three front doors to show.
type Session struct {
	SetupNeeded bool   `json:"setup_needed"` // no account yet: first run
	SignedIn    bool   `json:"signed_in"`
	Username    string `json:"username,omitempty"`
}

// Credentials signs in, or creates the only account on first run.
type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// ---- Status ----

// Status is the strip at the top of every page, and what Home needs to explain trouble.
type Status struct {
	Version   string          `json:"version"`
	Paused    bool            `json:"paused"`
	Ytdlp     YtdlpStatus     `json:"ytdlp"`
	Libraries []LibraryHealth `json:"libraries"`
	Moving    *Moving         `json:"moving,omitempty"`
	// Deleting is set while videos are being deleted, and after that until someone has read what did not go.
	Deleting *Deleting `json:"deleting,omitempty"`
}

// Deleting is how far deleting many videos is.
type Deleting struct {
	Total   int `json:"total"`
	Waiting int `json:"waiting"` // still to go
	Kept    int `json:"kept"`    // stayed after all, as their file was changed or moved meanwhile
	Unseen  int `json:"unseen"`  // stayed, as dlish could not look at their files
	Listed  int `json:"listed"`  // stayed, as a subscription came to want them by itself meanwhile
	Stopped int `json:"stopped"` // stayed, as someone stopped the deleting before their turn
	Stuck   int `json:"stuck"`   // files that could not be deleted yet; dlish tries again by itself
	// Unsubscribed are the titles of the subscriptions that ended with it.
	Unsubscribed []string `json:"unsubscribed"`
	// Problem is a sentence if it cannot go on now, as when a disk is away.
	Problem string `json:"problem,omitempty"`
}

// YtdlpStatus describes the downloader dlish keeps up to date.
type YtdlpStatus struct {
	Current  string `json:"current"`
	Channel  string `json:"channel"`
	Pinned   bool   `json:"pinned"`
	Updating bool   `json:"updating"`
	// Problem is a sentence when the last update or roll back needs explaining.
	Problem string `json:"problem,omitempty"`
}

// LibraryHealth says whether dlish can write to a library now, and how full its disk is.
type LibraryHealth struct {
	LibraryID  int64  `json:"library_id"`
	Problem    string `json:"problem,omitempty"`
	FreeBytes  int64  `json:"free_bytes"`
	TotalBytes int64  `json:"total_bytes"`
}

// ---- Looking a link up ----

// LookupRequest asks what a link is and where it would go. Nothing is stored.
type LookupRequest struct {
	URL string `json:"url"`
	// LibraryID previews a different library from the one the rules choose. Zero follows the rules.
	LibraryID int64 `json:"library_id,omitempty"`
}

// PreviewRequest asks where a lookup would go. Zero follows the rules as they are now.
type PreviewRequest struct {
	LibraryID int64 `json:"library_id"`
	// Pick asks what a choice of videos from a listing would come to.
	Pick *Pick `json:"pick,omitempty"`
	// Skip is what a subscription would leave out. Leave it out for a download that happens once.
	Skip *Skip `json:"skip,omitempty"`
}

// Skip is what a subscription leaves out. Zero values leave out nothing.
type Skip struct {
	Shorts      bool `json:"shorts"`
	Replays     bool `json:"replays"` // of live streams
	MembersOnly bool `json:"members_only"`
	// Words are words or phrases in the title. Case does not matter, and only whole words count.
	Words              []string `json:"words"`
	ShorterThanSeconds int64    `json:"shorter_than_seconds"`
	LongerThanSeconds  int64    `json:"longer_than_seconds"`
}

// Pick is a choice of videos from a listing.
type Pick struct {
	// What is "all", "newest", "since", "chosen", or "none" to subscribe to new videos only.
	What    string `json:"what"`
	Newest  int    `json:"newest,omitempty"`
	Since   string `json:"since,omitempty"`   // a day, such as 2026-12-27
	Entries []int  `json:"entries,omitempty"` // for "chosen": ListingEntry.Index
	// Again also takes those that were deleted or skipped before.
	Again bool `json:"again,omitempty"`
}

// PickCount is what a choice comes to, so that a button can say it.
type PickCount struct {
	New int `json:"new"` // to download
	// IsLimit means it may be fewer, as some videos show their date or length only on their own page.
	IsLimit bool `json:"is_limit"`
	Have    int  `json:"have"`
	Queued  int  `json:"queued"`
	Removed int  `json:"removed"` // deleted or skipped before; they stay that way
	Skipped int  `json:"skipped"` // left out by PreviewRequest.Skip
}

// Lookup is the answer. Exactly one of Media and Listing is set.
type Lookup struct {
	Recording bool `json:"recording,omitempty"`
	// ID identifies this answer for a few minutes, so adding it needs no second probe.
	ID       string   `json:"id"`
	Media    *Media   `json:"media,omitempty"`
	Listing  *Listing `json:"listing,omitempty"`
	Decision Decision `json:"decision"`
	// Destination is where it would be filed. For a listing it is an example, with a guessed date.
	Destination *Destination `json:"destination,omitempty"`
	// Existing is set when dlish already knows this video.
	Existing *Item `json:"existing,omitempty"`
	// Picked answers PreviewRequest.Pick.
	Picked *PickCount `json:"picked,omitempty"`
}

// Media is one video or track.
type Media struct {
	StartsAt        *time.Time       `json:"starts_at,omitempty"`
	Late            bool             `json:"late,omitempty"`
	Partial         bool             `json:"partial,omitempty"`
	Extractor       string           `json:"extractor"`
	VideoID         string           `json:"video_id"`
	URL             string           `json:"url"`
	Site            string           `json:"site"`
	Title           string           `json:"title"`
	Description     string           `json:"description"`
	Channel         string           `json:"channel"`
	ChannelID       string           `json:"channel_id"`
	DurationSeconds int64            `json:"duration_seconds"` // zero when unknown
	PublishedAt     *time.Time       `json:"published_at"`
	Kind            model.Kind       `json:"kind"`
	LiveStatus      model.LiveStatus `json:"live_status"`
	SizeBytes       int64            `json:"size_bytes"` // estimate; zero when unknown
	// Thumbnail is a path on this server, so the browser never contacts the site.
	Thumbnail string `json:"thumbnail,omitempty"`
}

// Listing is a playlist or channel.
type Listing struct {
	URL       string         `json:"url"`
	Site      string         `json:"site"`
	Title     string         `json:"title"`
	Channel   string         `json:"channel"`
	Source    model.Source   `json:"source"`
	Count     int            `json:"count"`
	Entries   []ListingEntry `json:"entries"` // the first page of them; see GET /lookup/{id}/entries
	Thumbnail string         `json:"thumbnail,omitempty"`
	// SubscriptionID is set when someone subscribed to it already.
	SubscriptionID int64 `json:"subscription_id,omitempty"`
}

// ListingEntry is one row of a listing.
type ListingEntry struct {
	Index           int    `json:"index"` // its place in the listing, from 0
	Title           string `json:"title"`
	URL             string `json:"url"`
	DurationSeconds int64  `json:"duration_seconds"`
	// Known is empty for a video dlish does not know, else "have", "queued" or "removed".
	Known string `json:"known,omitempty"`
}

// Decision explains where something goes. Overridden means a person chose the library.
type Decision struct {
	LibraryID  int64     `json:"library_id"`
	RuleID     int64     `json:"rule_id,omitempty"` // zero: no rule fitted, or overridden
	Overridden bool      `json:"overridden"`
	Text       string    `json:"text"`
	Verdicts   []Verdict `json:"verdicts"` // one per rule, in order
}

// Verdict is what one rule said.
type Verdict struct {
	RuleID    int64  `json:"rule_id"`
	LibraryID int64  `json:"library_id"`
	Outcome   string `json:"outcome"` // see routing.Outcome
	Text      string `json:"text"`
}

// Destination is a full path, split where the interface breaks the lines.
type Destination struct {
	Root     string   `json:"root"`    // the library's folder
	Folders  []string `json:"folders"` // below Root
	FileName string   `json:"file_name"`
}

// AddRequest downloads a lookup.
type AddRequest struct {
	Record    bool   `json:"record,omitempty"`
	LookupID  string `json:"lookup_id"`
	LibraryID int64  `json:"library_id,omitempty"` // zero follows the rules
	ProfileID int64  `json:"profile_id,omitempty"` // zero uses the library's
	// Again confirms downloading a video that was deleted or went missing.
	Again bool `json:"again,omitempty"`
}

// ---- Whole channels and playlists ----

// AddShowRequest downloads videos of a listing that was looked up, and may subscribe to it.
type AddShowRequest struct {
	LookupID  string `json:"lookup_id"`
	LibraryID int64  `json:"library_id,omitempty"` // zero follows the rules
	ProfileID int64  `json:"profile_id,omitempty"` // zero uses the library's
	Subscribe bool   `json:"subscribe"`
	Pick      Pick   `json:"pick"`
	Skip      *Skip  `json:"skip,omitempty"` // only for a subscription
}

// AddedShow is what came of it.
type AddedShow struct {
	SubscriptionID int64     `json:"subscription_id,omitempty"` // zero unless subscribed
	Counts         PickCount `json:"counts"`
}

// Subscription is a channel or playlist dlish checks for new videos.
type Subscription struct {
	ID              int64        `json:"id"`
	Title           string       `json:"title"`
	Source          model.Source `json:"source"`
	Site            string       `json:"site"`
	URL             string       `json:"url"`
	LibraryID       int64        `json:"library_id"` // for new videos; zero if that library is gone
	ProfileID       int64        `json:"profile_id"` // zero uses the library's
	Paused          bool         `json:"paused"`
	Skip            Skip         `json:"skip"`
	KeepLast        int          `json:"keep_last"`        // keeps this many of its newest videos; zero keeps all
	KeepDays        int          `json:"keep_days"`        // keeps videos for so long after they arrive; zero is for ever
	DeleteUnwatched bool         `json:"delete_unwatched"` // whether those limits also delete videos nobody has watched
	// UnclearCount is how many videos stay although there are more than KeepLast, as in KeepPreview. The list
	// leaves it out.
	UnclearCount int        `json:"unclear_count,omitempty"`
	Checking     bool       `json:"checking"` // now
	CheckedAt    *time.Time `json:"checked_at,omitempty"`
	NextCheck    *time.Time `json:"next_check_at,omitempty"`
	// EveryHours is how often it is checked.
	EveryHours int `json:"every_hours"`
	// Problem is a sentence when the last check failed.
	Problem      string `json:"problem,omitempty"`
	ItemCount    int    `json:"item_count"`
	WaitingCount int    `json:"waiting_count"`
	// MembersCount is how many videos dlish tried and only paying members may watch. They are left alone.
	MembersCount int `json:"members_count"`
	// LeftOut is how many listed videos the settings leave out, by why.
	LeftOut LeftOut `json:"left_out"`
	// LoginSite is a site that wants a signed-in account before the rest is downloaded.
	LoginSite string `json:"login_site,omitempty"`
	NewCount  int    `json:"new_count"` // arrived in the last day
	SizeBytes int64  `json:"size_bytes"`
	// Watch is where to watch it, once an episode is on disk in a library of shows.
	Watch *ShowPlace `json:"watch,omitempty"`
	// Latest are its videos with the latest news first: 2 in the list, more for one subscription.
	Latest []Item `json:"latest"`
}

// LeftOut counts the videos that a subscription lists and does not download.
type LeftOut struct {
	// Members are left out only because they are for paying members. dlish looks again whether they still are.
	Members int `json:"members"`
	Skipped int `json:"skipped"` // of another kind that it skips
	NoRoom  int `json:"no_room"` // older than all that it keeps
}

// ShowPlace is what GET /shows wants to know.
type ShowPlace struct {
	LibraryID int64  `json:"library_id"`
	Key       string `json:"key"`
}

// SubscriptionChange changes what it names about a subscription. Everything else stays as it is, whatever the
// page that sends it was showing. Videos already filed stay put.
type SubscriptionChange struct {
	LibraryID *int64 `json:"library_id,omitempty"`
	ProfileID *int64 `json:"profile_id,omitempty"`
	Paused    *bool  `json:"paused,omitempty"`
	Skip      *Skip  `json:"skip,omitempty"`
	// Keep changes the limits, which delete the videos beyond them.
	Keep *KeepRequest `json:"keep,omitempty"`
	// Agreed holds the videos of the KeepPreview that a person said yes to. If new limits, or going on after
	// a pause, would delete another one, nothing changes, and the answer is an error with a fresh preview.
	Agreed []int64 `json:"agreed,omitempty"`
}

// KeepRequest names limits to change. The others stay as they are.
type KeepRequest struct {
	KeepLast        *int  `json:"keep_last,omitempty"`
	KeepDays        *int  `json:"keep_days,omitempty"`
	DeleteUnwatched *bool `json:"delete_unwatched,omitempty"` // whether those limits also delete videos nobody has watched
}

// KeepPreview is what limits would delete.
type KeepPreview struct {
	SizeBytes int64         `json:"size_bytes"`
	Videos    []DoomedVideo `json:"videos"` // the newest first
	// UnclearCount is how many videos stay because neither dates nor the listing tell whether they are among
	// the newest.
	UnclearCount int `json:"unclear_count"`
}

// DoomedVideo is one that a limit would delete.
type DoomedVideo struct {
	ItemID      int64      `json:"item_id"`
	Title       string     `json:"title"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
}

// ---- Deleting many videos ----

// DeleteScope names what to delete. A show goes as a whole: its subscription, its waiting videos and its files.
type DeleteScope struct {
	ItemIDs         []int64 `json:"item_ids,omitempty"`
	SubscriptionIDs []int64 `json:"subscription_ids,omitempty"`
	// Shows are shows on disk, with or without a subscription.
	Shows []ShowPlace `json:"shows,omitempty"`
}

// DeletePlan is what deleting comes to. Every video that it touches is in exactly one of the three lists.
type DeletePlan struct {
	SizeBytes int64          `json:"size_bytes"` // what Goes frees
	Goes      []PlannedVideo `json:"goes"`
	// Choose are videos that go only if the person ticks them, because someone else may want them.
	Choose []PlannedVideo `json:"choose"`
	Stays  []PlannedVideo `json:"stays"`
	// LeftFiles stay although their video goes or may go: dlish did not write them, or they have changed since.
	LeftFiles     []string   `json:"left_files"`
	ShowFiles     []ShowFile `json:"show_files"`
	Subscriptions []string   `json:"subscriptions"` // the titles of those that end
	// IsUnsure is set if nobody noted whether dlish wrote some of the files that go, as for videos from before it did.
	IsUnsure bool `json:"is_unsure"`
}

// PlannedVideo is one video of a DeletePlan.
type PlannedVideo struct {
	Archived    bool       `json:"archived,omitempty"`
	ItemID      int64      `json:"item_id"`
	Key         string     `json:"key"` // tells it from another video that has its ID by the time of the answer
	Title       string     `json:"title"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	SizeBytes   int64      `json:"size_bytes"`
	IsWaiting   bool       `json:"is_waiting"` // waits to be downloaded: it leaves the queue
	HasFiles    bool       `json:"has_files"`  // files of it go. One that waits can have some from an earlier time
	WantedBy    []string   `json:"wanted_by"`  // the titles of other shows that want it
	IsAsked     bool       `json:"is_asked"`   // someone added it by its own link
	// Why is why it stays: "changed" (its file is not as dlish left it), "missing" (its file is not where dlish put
	// it), "filing" (it is being filed) or "unseen" (dlish cannot look at its files). Empty for one that goes.
	Why string `json:"why,omitempty"`
}

// ShowFile is a file of a show itself, such as its poster. It goes only once the show has no video left.
type ShowFile struct {
	Path string `json:"path"`
	Goes bool   `json:"goes"` // false if dlish did not write it, does not know who did, or it has changed since
}

// DeleteRequest is a yes to a DeletePlan.
type DeleteRequest struct {
	Scope  DeleteScope     `json:"scope"`
	Agreed DeleteAgreement `json:"agreed"`
}

// DeleteAgreement holds every video of the DeletePlan. If deleting would do anything else by now, nothing changes, and the
// answer is an error with a fresh plan.
type DeleteAgreement struct {
	Goes   []ShownVideo `json:"goes"`
	Ticked []ShownVideo `json:"ticked"` // of Choose
	Stays  []ShownVideo `json:"stays"`  // Stays, and those of Choose without a tick
}

// ShownVideo is a PlannedVideo as the person saw it.
type ShownVideo struct {
	ItemID   int64  `json:"item_id"`
	Key      string `json:"key"`
	HasFiles bool   `json:"has_files"`
}

// ---- Items and jobs ----

// Item is a video dlish knows, with its unfinished job if there is one.
type Item struct {
	ID          int64           `json:"id"`
	Media       Media           `json:"media"`
	State       model.ItemState `json:"state"`
	LibraryID   int64           `json:"library_id"`
	RouteReason string          `json:"route_reason"`
	AddedAt     time.Time       `json:"added_at"`
	Files       []File          `json:"files"`
	Job         *Job            `json:"job,omitempty"`
	// NoSubtitles are the languages its site had none in when dlish last asked.
	NoSubtitles []string `json:"no_subtitles,omitempty"`
	// LostSubtitles are those that did not come with the others, although there may be some.
	LostSubtitles []string `json:"lost_subtitles,omitempty"`
	// IsDoomed is set if someone agreed to delete it and its turn has not come. Adding it again keeps it.
	IsDoomed bool `json:"is_doomed,omitempty"`
}

// SubtitlesRequest asks for the subtitles of videos that are on disk.
type SubtitlesRequest struct {
	Languages []string `json:"languages"` // as in Profile.SubLangs; at least one
	Auto      bool     `json:"auto"`      // machine-made ones will do where there are no others
}

// AskedSubtitles is what came of asking for every video of a subscription or library.
type AskedSubtitles struct {
	QueuedCount int `json:"queued_count"`
	// KnownCount is how many were passed over because their site had none before.
	KnownCount int `json:"known_count"`
}

// DeletePreview says what deleting a video would do now, file by file. If no file goes, deleting is refused.
// If none stays either, none is where dlish put it, and POST /items/{id}/missing notes that.
type DeletePreview struct {
	Goes []File `json:"goes"`
	// Stays are files that dlish did not write, or that have changed since.
	Stays   []File `json:"stays"`
	Missing []File `json:"missing"`
	// IsUnsure is set if nobody noted whether dlish wrote those that go, as for videos from before it did.
	IsUnsure bool `json:"is_unsure"`
}

// DeletedItem is what came of deleting a video. Its entry stays, so that it is not fetched again.
type DeletedItem struct {
	Item Item `json:"item"`
	// Left are files that stay, because dlish did not write them or they have changed since.
	Left []string `json:"left"`
	// Problem is a sentence if files could not be deleted yet. dlish tries again by itself.
	Problem string `json:"problem,omitempty"`
}

// File is one file on disk, as an absolute path in the container.
type File struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"size_bytes"`
}

// Job is a download in progress, waiting or stuck.
type Job struct {
	RecordedBytes int64            `json:"recorded_bytes,omitempty"`
	ID            int64            `json:"id"`
	ItemID        int64            `json:"item_id"`
	Kind          string           `json:"kind"` // download, recording, or subtitles for a video that is on disk already
	State         model.JobState   `json:"state"`
	Attempt       int              `json:"attempt"`
	RunAfter      *time.Time       `json:"run_after,omitempty"`
	Class         model.ErrorClass `json:"error_class,omitempty"`
	Error         string           `json:"error,omitempty"`  // a sentence for a person
	Detail        string           `json:"detail,omitempty"` // yt-dlp's own text
	Progress      *Progress        `json:"progress,omitempty"`
	// Site is what the limit of one download at a time applies to, such as youtube.com for its music too.
	Site string `json:"site"`
	// Held is a sentence saying why it does not start although its time has come: its library's disk is
	// away, or its site wants someone signed in.
	Held string `json:"held,omitempty"`
	// Behind means it came with a show and waits behind pasted links. Adding it by its own link moves it up.
	Behind bool `json:"behind"`
	// Noted means it stopped at a members-only video of a show, which the show mentions and Home does not.
	Noted bool `json:"noted"`
}

// Hold is downloads that wait for one thing a person can put right. They go on by themselves after it.
type Hold struct {
	Count     int    `json:"count"`
	LibraryID int64  `json:"library_id,omitempty"` // whose disk has the problem
	Problem   string `json:"problem,omitempty"`    // that problem, as a sentence
	Site      string `json:"site,omitempty"`       // or the site that wants a signed-in account
}

// Progress is live. It is not stored.
type Progress struct {
	LiveSeconds     int64   `json:"live_seconds,omitempty"`
	ElapsedSeconds  int64   `json:"elapsed_seconds,omitempty"`
	Stage           string  `json:"stage"` // download, merge or file; or subtitles, which has no percentage
	DownloadedBytes int64   `json:"downloaded_bytes"`
	TotalBytes      int64   `json:"total_bytes"` // zero when unknown
	Percent         float64 `json:"percent"`     // never goes backwards within one attempt
	BytesPerSecond  float64 `json:"bytes_per_second"`
	ETASeconds      int64   `json:"eta_seconds"`
}

// Home is everything the first page shows.
type Home struct {
	NeedsYou    []Item `json:"needs_you"`
	Downloading []Item `json:"downloading"`
	Waiting     []Item `json:"waiting"`      // the next ones, in the order they run
	QueuedCount int    `json:"queued_count"` // all that wait their turn, shown or not
	Holds       []Hold `json:"holds"`
	Arrived     []Item `json:"arrived"` // newest first
}

// Event is one server-sent message. Only the field named by Type is set. After "resync" the app
// reloads what it shows, and after "subscriptions" those.
type Event struct {
	Type   string  `json:"type"` // item, status, subscriptions or resync
	Item   *Item   `json:"item,omitempty"`
	Status *Status `json:"status,omitempty"`
}

// ---- Libraries, rules and profiles ----

// Library is a named destination.
type Library struct {
	ID           int64        `json:"id"`
	Name         string       `json:"name"`
	Path         string       `json:"path"`
	Layout       model.Layout `json:"layout"`
	Template     string       `json:"template"` // empty: the layout's default
	ProfileID    int64        `json:"profile_id"`
	JellyfinPath string       `json:"jellyfin_path"`
	IsDefault    bool         `json:"is_default"`
	ItemCount    int          `json:"item_count"`
	SizeBytes    int64        `json:"size_bytes"`
}

// Rule sends matching links to a library.
type Rule struct {
	ID        int64 `json:"id"`
	LibraryID int64 `json:"library_id"`
	Match     Match `json:"match"`
	// UnreachableBecause is a sentence when an earlier rule always wins.
	UnreachableBecause string `json:"unreachable_because,omitempty"`
}

// Match mirrors model.Match with durations in seconds.
type Match struct {
	Kinds              []model.Kind    `json:"kinds,omitempty"`
	Sources            []model.Source  `json:"sources,omitempty"`
	Sites              []string        `json:"sites,omitempty"`
	Channels           []model.NamedID `json:"channels,omitempty"`
	Playlists          []model.NamedID `json:"playlists,omitempty"`
	URLContains        []string        `json:"url_contains,omitempty"`
	LongerThanSeconds  int64           `json:"longer_than_seconds,omitempty"`
	ShorterThanSeconds int64           `json:"shorter_than_seconds,omitempty"`
}

// RuleOrder lists every rule ID in its new order.
type RuleOrder struct {
	IDs []int64 `json:"ids"`
}

// Profile is a quality choice.
type Profile struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	AudioOnly    bool     `json:"audio_only"`
	MaxHeight    int      `json:"max_height"` // zero: best available
	SubLangs     []string `json:"sub_langs"`
	AutoSubs     bool     `json:"auto_subs"`
	SponsorBlock bool     `json:"sponsorblock"`
	ExtraArgs    []string `json:"extra_args"`
}

// ---- Settings ----

// Settings is the single settings page.
type Settings struct {
	YtdlpChannel string   `json:"ytdlp_channel"` // nightly or stable
	AutoUpdate   bool     `json:"auto_update"`
	MaxDownloads int      `json:"max_downloads"`
	AllowedLAN   []string `json:"allowed_lan"` // networks downloads may reach despite being private
}

// Cookies describes the stored cookies for one site. Their content is never returned.
type Cookies struct {
	Site     string     `json:"site"`
	LastOKAt *time.Time `json:"last_ok_at"`
}

// ---- Re-filing ----

type MoveScope struct {
	LibraryID int64        `json:"library_id,omitempty"`
	Selection *DeleteScope `json:"selection,omitempty"`
	Target    int64        `json:"target,omitempty"`
	Rules     bool         `json:"rules,omitempty"`
}
type MoveRequest struct {
	Scope MoveScope `json:"scope"`
	Token string    `json:"token"`
}
type MovePlan struct {
	Videos []MoveVideo `json:"videos"`
	Stay   int         `json:"stay"`
	Token  string      `json:"token"`
}
type MoveVideo struct {
	ID      int64    `json:"id"`
	Title   string   `json:"title"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Why     string   `json:"why"`
	Files   []string `json:"files,omitempty"`
	Removes bool     `json:"removes,omitempty"`
}
type Moving struct {
	Deferred int      `json:"deferred,omitempty"`
	Total    int      `json:"total"`
	Waiting  int      `json:"waiting"`
	Moved    int      `json:"moved"`
	Problem  string   `json:"problem,omitempty"`
	Problems []string `json:"problems"`
}

// Imports keep the paths and file observations on the server.
type ImportScan struct {
	LibraryID int64  `json:"library_id"`
	Folder    string `json:"folder"`
	Site      string `json:"site"`
}
type ImportChoice struct {
	Rows []int `json:"rows"`
}
type ImportEntry struct {
	Path     string   `json:"path"`
	Title    string   `json:"title"`
	Site     string   `json:"site"`
	VideoID  string   `json:"video_id"`
	Source   string   `json:"source"`
	Sidecars []string `json:"sidecars"`
	Problem  string   `json:"problem"`
	Replaces []string `json:"replaces"`
	Saved    bool     `json:"saved"`
}
type ImportStatus struct {
	ID      string        `json:"id"`
	Phase   string        `json:"phase"`
	Count   int           `json:"count"`
	Total   int           `json:"total"`
	Problem string        `json:"problem"`
	Entries []ImportEntry `json:"entries"`
}

// Notifications never returns the webhook address, even in part.
type Notifications struct {
	Saved    bool   `json:"saved"`
	Format   string `json:"format"`
	Problems bool   `json:"problems"`
	Videos   bool   `json:"videos"`
	Failure  string `json:"failure,omitempty"`
}

type NotificationChange struct {
	Address  string `json:"address"` // empty keeps the saved address
	Origin   string `json:"origin"`  // optional dlish address for links
	Format   string `json:"format"`
	Problems bool   `json:"problems"`
	Videos   bool   `json:"videos"`
}
