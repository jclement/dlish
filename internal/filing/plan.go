// Planning: from a video and its library to every path that will be written. Nothing here touches
// a disk, so the interface can show the result before anything is downloaded.
package filing

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Request is what filing needs to know about one video.
type Request struct {
	CompleteFolder bool // the episode may already be in place while its show still needs moving
	Library        model.Library
	Media          model.Media
	// Playlist is set when the video belongs to a playlist or channel listing. In a show library a
	// playlist becomes the series, in place of the video's channel. A channel listing names the series
	// too, so that a video made with someone else stays in the show it was listed in.
	Playlist *model.Listing
	// Season and Episode are the permanent number the store allocated. Only shows need them.
	Season, Episode int
	// ShowFolder is the folder this series already has. Folders keep the name they were created
	// with, because renaming one loses watched state in Jellyfin. Empty means name it now.
	ShowFolder string
	// AddedAt stands in when the site gives no date. Use the time the item was first queued.
	AddedAt time.Time
}

// FileKind says what a filed file is.
type FileKind string

const (
	FileMedia     FileKind = "media"
	FileThumbnail FileKind = "thumbnail"
	FileSubtitle  FileKind = "subtitle"
	FileInfo      FileKind = "info"
	FileNFO       FileKind = "nfo"
	FileArtwork   FileKind = "artwork" // a show's poster or fanart
)

// Move takes one staged file to its place. Paths use "/" and are relative: From to the job's
// staging folder, To to the library.
type Move struct {
	// During a library move, a temporary name can hold the old NFO or a case-only rename.
	Index      int      `json:"transfer,omitempty"`
	Retired    bool     `json:"retired,omitempty"`
	Removed    bool     `json:"removed,omitempty"`
	Changed    int64    `json:"changed,omitempty"`
	Retire     string   `json:"retire,omitempty"`
	Incomplete bool     `json:"incomplete,omitempty"`
	Digest     string   `json:"digest,omitempty"`
	Linked     bool     `json:"linked,omitempty"`
	Temporary  bool     `json:"temporary,omitempty"`
	Copy       bool     `json:"copy,omitempty"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Kind       FileKind `json:"kind"`
	// Shared files belong to the whole show. Whichever video arrives first supplies them.
	Shared bool `json:"shared,omitempty"`
	// KeepExisting leaves a file that is already at To alone instead of failing.
	KeepExisting bool  `json:"keep_existing,omitempty"`
	Size         int64 `json:"size,omitempty"`
	// Found is set when a file was at To before this job came to it.
	Found bool   `json:"found,omitempty"`
	Claim string `json:"claim,omitempty"`
	Free  bool   `json:"free,omitempty"`

	PlacedAt time.Time `json:"placed_at,omitzero"`
	modified time.Time // read from the disk once the file is in place
	content  []byte    // for files dlish writes itself
}

// Plan is every path one video will occupy, sidecars first and the video last.
type Plan struct {
	Moves []Move
	// ShowFolder is the series folder, for shows only. Store it, and pass it in later requests.
	ShowFolder string
	// Rejected are staged files that will not be filed: unknown types, and duplicates.
	Rejected []string
}

// MediaPath returns where the video itself goes.
func (p Plan) MediaPath() string { return p.Moves[len(p.Moves)-1].To }

// Names of files in a staging folder. yt-dlp is told to write "media.%(ext)s"; the engine adds
// poster and fanart for shows; the NFO files are ours.
const (
	stagedPrefix  = "media."
	stagedInfo    = "media.info.json"
	stagedShowNFO = "dlish-show.nfo"
	stagedItemNFO = "dlish-item.nfo"
)

// The only types that ever leave staging. A hostile site can deliver any file as a "subtitle".
var (
	mediaExtensions = []string{"mkv", "mp4", "webm", "m4v", "mov", "avi", "flv", "ts", "3gp", "mpg", "ogv",
		"m4a", "mp3", "opus", "ogg", "flac", "wav", "aac", "mka"}
	imageExtensions    = []string{"jpg", "jpeg", "png", "webp"}
	subtitleExtensions = []string{"srt", "vtt", "ass", "ssa", "lrc"}
	subtitleLanguage   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,30}$`)
)

// NewPlan works out every destination path. staged lists the names in the job's staging folder;
// nil, before the download, assumes the usual files.
func NewPlan(req Request, staged []string) (Plan, error) {
	if staged == nil {
		staged = expectedFiles(req.Media)
	}
	return newPlan(req, staged, "")
}

func expectedFiles(media model.Media) []string {
	if media.Kind == model.KindAudio {
		return []string{stagedInfo, "media.jpg", "media.m4a"}
	}
	return []string{stagedInfo, "media.jpg", "media.mkv"}
}

// newPlan is NewPlan with a note that goes before the ID, used to tell apart two videos that
// would otherwise get one name.
func newPlan(req Request, staged []string, note string) (Plan, error) {
	if err := req.validate(); err != nil {
		return Plan{}, err
	}
	folder, base := req.name(note)
	plan := Plan{}
	if req.Library.Layout == model.LayoutShow {
		plan.ShowFolder, _, _ = strings.Cut(folder, "/")
	}
	moves, rejected := req.sortStaged(staged, plan.ShowFolder, path.Join(folder, base))
	plan.Rejected = rejected

	nfo, err := req.nfoMoves(plan.ShowFolder, path.Join(folder, base))
	if err != nil {
		return Plan{}, err
	}
	moves = append(nfo, moves...)
	isMedia := func(m Move) bool { return m.Kind == FileMedia }
	switch count := len(slices.DeleteFunc(slices.Clone(moves), func(m Move) bool { return !isMedia(m) })); {
	case count == 0:
		return Plan{}, ErrNoMedia
	case count > 1:
		return Plan{}, fmt.Errorf("the download left %d media files, and dlish cannot tell which one to file", count)
	}
	// The video goes last, so a library scan never finds one without its metadata.
	slices.SortStableFunc(moves, func(a, b Move) int {
		return boolToInt(isMedia(a)) - boolToInt(isMedia(b))
	})
	plan.Moves = moves
	return plan, nil
}

func (req Request) validate() error {
	switch {
	case req.Media.ID == "" || req.Media.Extractor == "":
		return errors.New("cannot name a video that has no ID")
	case req.Media.PublishedAt.IsZero() && req.AddedAt.IsZero():
		return errors.New("cannot name a video without a publication date or the date it was added")
	case req.Library.Layout == model.LayoutShow && (req.Season < 0 || req.Episode <= 0):
		return errors.New("a video in a show needs its season and episode number")
	case req.ShowFolder != "" && (finishSegment(clean(req.ShowFolder)) != req.ShowFolder || len(req.ShowFolder) > 255):
		return fmt.Errorf("%q is not a safe folder name", req.ShowFolder)
	}
	if err := ValidateTemplate(req.Library.Layout, req.Library.Template); err != nil {
		return fmt.Errorf("naming template of library %q: %w", req.Library.Name, err)
	}
	return nil
}

// ---- Names ----

// name returns the folder and the file name without extension.
func (req Request) name(note string) (folder, base string) {
	template := req.Library.Template
	if template == "" {
		template = DefaultTemplate(req.Library.Layout)
	}
	v := req.values()
	segments := strings.Split(template, "/")
	last := len(segments) - 1
	var folders []string
	for i, segment := range segments[:last] {
		text := renderCapped(segment, v, maxBaseBytes)
		if i == 0 && req.Library.Layout == model.LayoutShow && req.ShowFolder != "" {
			text = req.ShowFolder
		}
		if text != "" { // such as {playlist} for a video that is in none
			folders = append(folders, text)
		}
	}

	tail := "[" + v["id"] + "]"
	if note != "" {
		tail = "(" + truncate(clean(note), maxValueBytes) + ") " + tail
	}
	room := maxBaseBytes - len(tail) - 1
	fileSegment := strings.TrimSuffix(segments[last], idSuffix)
	prefix := renderCapped(fileSegment, v, room)
	if req.Library.Layout == model.LayoutMusicVideo && startsWithArtist(prefix, v["artist"], folders) {
		// Jellyfin merges videos whose names start with their folder's name. This is a song named
		// after its artist, so put something in front: the date, unless the artist is called "20".
		// The three choices start differently, so the artist and the folder cannot rule out all.
		for _, lead := range []string{v["date"] + " - ", "Song - ", "Video - "} {
			if !startsWithArtist(lead, v["artist"], folders) {
				prefix = lead + renderCapped(fileSegment, v, room-len(lead))
				break
			}
		}
	}
	return strings.Join(folders, "/"), strings.TrimLeft(prefix+" "+tail, " ")
}

func startsWithArtist(name, artist string, folders []string) bool {
	return hasPrefixFold(name, artist) || len(folders) > 0 && hasPrefixFold(name, folders[len(folders)-1])
}

// Below either of these a number cannot come from a date, which gives S2026E010101 and the like.
const (
	firstYear        = 1000
	firstDateEpisode = 10101
)

func (req Request) values() values {
	media, date := req.Media, req.date()
	channelID, channel := media.ChannelID, media.Channel
	if req.Library.Layout == model.LayoutShow {
		channelID, channel = req.series()
	}
	// Without an ID the folder still needs brackets: a channel called "26" would otherwise be read
	// as season 20, and one called "Metadata" ignored.
	v := values{
		"channel":    capped(channel, media.Site, media.Extractor),
		"channel_id": cleanID(firstOf(channelID, media.Site, media.Extractor)),
		"title":      "Untitled",
		"id":         cleanID(media.ID),
		"site":       capped(media.Site, media.Extractor),
		"date":       date.Format(time.DateOnly),
		"year":       date.Format("2006"),
		"artist":     capped(req.artist(), media.Site, media.Extractor),
		"album":      capped(media.Album, "Singles"),
	}
	if title := clean(req.title()); strings.Trim(title, " .") != "" {
		v["title"] = title
	}
	if req.Library.Layout == model.LayoutShow {
		v["year"], v["episode"] = fmt.Sprintf("%04d", req.Season), fmt.Sprintf("%06d", req.Episode)
		if req.Season < firstYear || req.Episode < firstDateEpisode { // the site's own numbers
			v["year"], v["episode"] = fmt.Sprintf("%02d", req.Season), fmt.Sprintf("%02d", req.Episode)
		}
	}
	if media.TrackNumber > 0 {
		v["track"] = fmt.Sprintf("%02d", media.TrackNumber)
	}
	if req.isPlaylist() {
		v["playlist"], v["playlist_id"] = capped(req.Playlist.Title), cleanID(req.Playlist.ID)
	}
	return v
}

// capped returns the first candidate that is not empty once cleaned.
func capped(candidates ...string) string {
	for _, candidate := range candidates {
		if text := truncate(strings.Trim(clean(candidate), " ."), maxValueBytes); text != "" {
			return text
		}
	}
	return ""
}

func (req Request) date() time.Time {
	if req.Media.PublishedAt.IsZero() {
		return req.AddedAt.UTC()
	}
	return req.Media.PublishedAt.UTC()
}

func (req Request) artist() string { return firstOf(req.Media.Artist, req.Media.Channel) }

// title prefers the song's own name in music layouts, and drops a leading "Artist - ".
func (req Request) title() string {
	switch req.Library.Layout {
	case model.LayoutMusic:
		return firstOf(req.Media.Track, req.Media.Title)
	case model.LayoutMusicVideo:
		return withoutArtist(firstOf(req.Media.Track, req.Media.Title), req.artist())
	}
	return req.Media.Title
}

func withoutArtist(title, artist string) string {
	titleRunes, artistRunes := []rune(title), []rune(artist)
	if len(artistRunes) == 0 || len(titleRunes) <= len(artistRunes) ||
		!strings.EqualFold(string(titleRunes[:len(artistRunes)]), artist) {
		return title
	}
	rest := strings.TrimSpace(string(titleRunes[len(artistRunes):]))
	song := strings.TrimSpace(strings.TrimLeft(rest, "-–—:|"))
	if song == "" || song == rest { // no separator, as in "The Bandits" by "The Band"
		return title
	}
	return song
}

// ---- Series ----

func (req Request) isPlaylist() bool {
	return req.Playlist != nil && req.Playlist.Source == model.SourcePlaylist
}

func (req Request) series() (id, name string) {
	if req.isPlaylist() {
		return req.Playlist.ID, req.Playlist.Title
	}
	if req.Playlist != nil {
		return firstOf(req.Playlist.ChannelID, req.Playlist.ID), firstOf(req.Playlist.Channel, req.Playlist.Title, req.Media.Channel)
	}
	return req.Media.ChannelID, req.Media.Channel
}

// SeriesKey identifies the show a video belongs to, for episode numbers and frozen folder names.
// It uses the channel's name only when the site gives no ID.
func (req Request) SeriesKey() string {
	id, name := req.series()
	// A channel's videos and its listing often have two extractors, and a single video must join the
	// channel's show. A playlist may hold videos of several.
	extractor, kind := req.Media.Extractor, "channel"
	if req.isPlaylist() {
		extractor, kind = firstOf(req.Playlist.Extractor, extractor), "playlist"
	}
	if id == "" {
		kind, id = kind+"-name", foldKey(strings.TrimSpace(name))
	}
	return extractor + ":" + kind + ":" + id
}

// ShowFolders returns names for a new series folder, best first. The second is for when another
// series in the library already has the first.
func (req Request) ShowFolders() []string {
	template := req.Library.Template
	if template == "" {
		template = DefaultTemplate(model.LayoutShow)
	}
	segment, _, _ := strings.Cut(template, "/")
	v := req.values()
	first := renderCapped(segment, v, maxBaseBytes)
	unique := v.with("channel_id", v["channel_id"]+"-"+shortHash(req.SeriesKey()))
	return []string{first, renderCapped(segment, unique, maxBaseBytes)}
}

// ---- Files ----

// sortStaged decides what each staged file is and where it goes.
func (req Request) sortStaged(staged []string, showFolder, base string) (moves []Move, rejected []string) {
	taken := map[string]bool{}
	names := slices.Clone(staged)
	slices.Sort(names)
	for _, name := range names {
		if name == stagedShowNFO || name == stagedItemNFO {
			continue // left by an earlier attempt; written again below
		}
		kind, suffix, ok := identify(name)
		move := Move{From: name, To: base + suffix, Kind: kind}
		if kind == FileArtwork {
			ok = ok && req.Library.Layout == model.LayoutShow
			move.To, move.Shared, move.KeepExisting = path.Join(showFolder, suffix), true, true
		}
		if !ok || taken[foldKey(move.To)] {
			rejected = append(rejected, name)
			continue
		}
		taken[foldKey(move.To)] = true
		moves = append(moves, move)
	}
	return moves, rejected
}

// identify recognises a staged file by name. suffix is what follows the base name, or the whole
// name for artwork.
func identify(name string) (kind FileKind, suffix string, ok bool) {
	if name == stagedInfo {
		return FileInfo, ".info.json", true
	}
	stem, extension, found := cutLast(name, ".")
	extension = strings.ToLower(extension)
	if !found {
		return "", "", false
	}
	if stem == "poster" || stem == "fanart" {
		return FileArtwork, stem + "." + extension, slices.Contains(imageExtensions, extension)
	}
	if stem+"." == stagedPrefix {
		switch suffix = "." + extension; {
		case slices.Contains(mediaExtensions, extension):
			return FileMedia, suffix, true
		case slices.Contains(imageExtensions, extension):
			return FileThumbnail, suffix, true
		case slices.Contains(subtitleExtensions, extension):
			return FileSubtitle, suffix, true
		}
		return "", "", false
	}
	language, isOurs := strings.CutPrefix(stem, stagedPrefix)
	if isOurs && slices.Contains(subtitleExtensions, extension) && subtitleLanguage.MatchString(language) {
		return FileSubtitle, "." + language + "." + extension, true
	}
	return "", "", false
}

// nfoMoves builds the NFO files a layout wants. Music needs none, because Jellyfin reads its
// embedded tags, and plain means plain.
func (req Request) nfoMoves(showFolder, base string) ([]Move, error) {
	media, date := req.Media, req.date().Format(time.DateOnly)
	title := firstOf(strings.TrimSpace(req.title()), "Untitled")
	id := uniqueID{Type: media.Extractor, Default: "true", Value: media.ID}
	var item, show any
	switch req.Library.Layout {
	case model.LayoutShow:
		seriesID, seriesName := req.series()
		seriesName = firstOf(seriesName, media.Site)
		show = showNFO{Title: seriesName, Studio: siteName(media.Site),
			UniqueID: uniqueID{Type: "Custom", Value: media.Extractor + "-" + firstOf(seriesID, seriesName)}}
		item = episodeNFO{Title: title, ShowTitle: seriesName, Season: req.Season, Episode: req.Episode,
			Aired: date, Plot: media.Description, Tags: media.Tags, UniqueID: id}
	case model.LayoutVideo:
		item = movieNFO{Title: title, Plot: media.Description, Premiered: date, Studio: media.Channel, UniqueID: id}
	case model.LayoutMusicVideo:
		item = musicVideoNFO{Title: title, Artist: firstOf(req.artist(), media.Site), Album: media.Album, Premiered: date}
	}
	var moves []Move
	if show != nil {
		content, err := encodeNFO(show)
		if err != nil {
			return nil, err
		}
		moves = append(moves, Move{From: stagedShowNFO, To: path.Join(showFolder, showNFOName), Kind: FileNFO,
			Shared: true, KeepExisting: true, content: content})
	}
	if item != nil {
		content, err := encodeNFO(item)
		if err != nil {
			return nil, err
		}
		moves = append(moves, Move{From: stagedItemNFO, To: base + ".nfo", Kind: FileNFO, content: content})
	}
	return moves, nil
}

// ---- Small helpers ----

func cutLast(text, separator string) (before, after string, found bool) {
	at := strings.LastIndex(text, separator)
	if at < 0 {
		return text, "", false
	}
	return text[:at], text[at+len(separator):], true
}

func firstOf(candidates ...string) string {
	for _, candidate := range candidates {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
