// The part of the contract that is about watching. See types.go.
package api

import "time"

// ---- Browsing ----

// WatchCard is one picture to choose: a video, or a show when ShowKey is set and Episodes is above zero.
type WatchCard struct {
	ChannelKey      string     `json:"channel_key,omitempty"` // for the same-channel offer while sorting
	GroupID         int64      `json:"group_id,omitempty"`
	Archived        bool       `json:"archived,omitempty"`
	ShowArchived    bool       `json:"show_archived,omitempty"`
	ItemID          int64      `json:"item_id"` // the video, or a show's newest episode
	LibraryID       int64      `json:"library_id"`
	ShowKey         string     `json:"show_key,omitempty"` // with LibraryID, names the show it belongs to
	Title           string     `json:"title"`
	Channel         string     `json:"channel"`
	Season          int        `json:"season,omitempty"`
	Episode         int        `json:"episode,omitempty"`
	DurationSeconds int64      `json:"duration_seconds"` // zero when unknown
	PublishedAt     *time.Time `json:"published_at"`
	ArrivedAt       time.Time  `json:"arrived_at"`
	PositionSeconds int64      `json:"position_seconds"` // where to go on; zero when not begun
	Watched         bool       `json:"watched"`          // for a show, all of it
	Episodes        int        `json:"episodes,omitempty"`
	Unwatched       int        `json:"unwatched,omitempty"` // of Episodes
	Thumbnail       string     `json:"thumbnail"`
}

// WatchFront is the top of the Watch page.
type WatchFront struct {
	Started []WatchCard `json:"started"` // last watched first
	Newest  []WatchCard `json:"newest"`
}

// WatchFound is what a search found, best first.
type WatchFound struct {
	Shows  []WatchCard  `json:"shows"`
	Videos []FoundVideo `json:"videos"`
	More   bool         `json:"more"`   // other videos match as well
	Unread int          `json:"unread"` // videos whose chapters and subtitles are not searched yet
	// Unreadable is how many could not be read, however often dlish tried.
	Unreadable int `json:"unreadable"`
}

// FoundVideo is a video that matches, with the lines in it that do.
type FoundVideo struct {
	Video   WatchCard `json:"video"`
	Moments []Moment  `json:"moments"`
}

// Moment is a line that was found.
type Moment struct {
	Kind         string     `json:"kind"`          // chapter, subtitle or description
	StartSeconds float64    `json:"start_seconds"` // when it is said; a description has no time
	Text         []TextPart `json:"text"`
}

// TextPart is a piece of a line.
type TextPart struct {
	Text    string `json:"text"`
	IsMatch bool   `json:"is_match,omitempty"` // it is a word that was asked for
}

// WatchShow is a show's page.
type WatchShow struct {
	GroupID  int64 `json:"group_id,omitempty"`
	Archived bool  `json:"archived,omitempty"`

	LibraryID   int64       `json:"library_id"`
	Key         string      `json:"key"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Fanart      string      `json:"fanart,omitempty"`
	Poster      string      `json:"poster,omitempty"`
	Episodes    []WatchCard `json:"episodes"` // in order
	NextID      int64       `json:"next_id"`  // what Play plays
	// SubscriptionID is a subscription that files here, or zero.
	SubscriptionID int64 `json:"subscription_id,omitempty"`
}

// ---- Playing ----

// Playback is everything the player needs. A failure to read the file is an error with a sentence.
type Playback struct {
	Video       WatchCard  `json:"video"`
	ShowTitle   string     `json:"show_title,omitempty"`
	Description string     `json:"description"`
	IsAudio     bool       `json:"is_audio"`
	Width       int        `json:"width,omitempty"`
	Height      int        `json:"height,omitempty"`
	Ways        []Way      `json:"ways"` // best first
	Captions    []Captions `json:"captions"`
	Chapters    []Chapter  `json:"chapters"`
	Next        *WatchCard `json:"next,omitempty"`
}

// Way is one way to play a video. The browser takes the first whose Type it can play.
type Way struct {
	Kind string `json:"kind"` // file, remux or convert
	Type string `json:"type"` // a media type with its codecs
	// URL is the file, or a playlist of pieces. A conversion's holds {viewer}, for the page's own name,
	// and {at}, for the second to start at.
	URL string `json:"url"`
}

// Captions is one subtitle file.
type Captions struct {
	Language string `json:"language"` // a tag such as "en" or "pt-BR"; "und" when unknown
	URL      string `json:"url"`
}

// Chapter is a named part of a video.
type Chapter struct {
	StartSeconds float64 `json:"start_seconds"`
	Title        string  `json:"title"`
}

// ProgressReport says how far someone is.
type ProgressReport struct {
	PositionSeconds float64 `json:"position_seconds"`
	DurationSeconds float64 `json:"duration_seconds"` // as the browser measured it
}

// ProgressSaved is the answer.
type ProgressSaved struct {
	Watched bool `json:"watched"` // the video just reached its end
}

// WatchedMark marks videos by hand.
type WatchedMark struct {
	ItemIDs []int64 `json:"item_ids"`
	Watched bool    `json:"watched"`
}

type VideoGroup struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Count     int    `json:"count"`
	Unwatched int    `json:"unwatched"`
}
type VideoGroups struct {
	Groups    []VideoGroup `json:"groups"`
	Ungrouped VideoGroup   `json:"ungrouped"`
	Archive   VideoGroup   `json:"archive"`
}

type SortRequest struct {
	Scope    *DeleteScope `json:"scope,omitempty"`
	GroupID  *int64       `json:"group_id,omitempty"`
	Archived *bool        `json:"archived,omitempty"`
	Watched  *bool        `json:"watched,omitempty"`
	Restore  []SortState  `json:"restore,omitempty"`
}

// Times in milliseconds preserve the exact order in Continue watching.
type SortState struct {
	ItemID     int64  `json:"item_id,omitempty"`
	LibraryID  int64  `json:"library_id,omitempty"`
	Key        string `json:"key,omitempty"`
	GroupID    *int64 `json:"group_id,omitempty"`
	ArchivedAt *int64 `json:"archived_at,omitempty"`
	UpdatedAt  *int64 `json:"updated_at,omitempty"`
	PositionMS int64  `json:"position_ms,omitempty"`
	WatchedAt  int64  `json:"watched_at,omitempty"`
}
