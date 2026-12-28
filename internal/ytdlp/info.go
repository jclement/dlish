package ytdlp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// info is yt-dlp's description of a video or list. Sites leave fields out and get types wrong, so
// it stays a map and every read says what it can live with.
type info map[string]any

func parseInfo(data []byte) (info, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // IDs can be numbers too long for a float
	var parsed info
	if err := decoder.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("reading yt-dlp's answer: %w", err)
	}
	if parsed == nil { // yt-dlp prints "null" after a failure
		return nil, fmt.Errorf("reading yt-dlp's answer: it was empty")
	}
	return parsed, nil
}

// ---- Tolerant reads ----

// text returns the first of keys that holds a non-empty string or number.
func (i info) text(keys ...string) string {
	for _, key := range keys {
		switch value := i[key].(type) {
		case string:
			if value = strings.TrimSpace(value); value != "" {
				return value
			}
		case json.Number:
			return value.String()
		}
	}
	return ""
}

// number returns the first of keys that holds a positive number, written as one or as text.
func (i info) number(keys ...string) float64 {
	for _, key := range keys {
		number, err := strconv.ParseFloat(i.text(key), 64)
		// The upper bound keeps conversions to int64 and time.Duration defined.
		if err == nil && number > 0 && number < math.MaxInt32*1e6 {
			return number
		}
	}
	return 0
}

func (i info) seconds(key string) time.Duration {
	number := i.number(key)
	if number > math.MaxInt32 {
		return 0
	}
	return time.Duration(number * float64(time.Second))
}

// list returns the strings of a list, or a lone string as a list of one.
func (i info) list(key string) []string {
	if single := i.text(key); single != "" {
		return []string{single}
	}
	values, _ := i[key].([]any)
	var texts []string
	for _, value := range values {
		if text := (info{"": value}).text(""); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// objects returns the members of a list that are objects.
func (i info) objects(key string) []info {
	values, _ := i[key].([]any)
	var found []info
	for _, value := range values {
		if object, ok := value.(map[string]any); ok {
			found = append(found, object)
		}
	}
	return found
}

// timeOf reads the first of keys that is a Unix time or a YYYYMMDD date.
func (i info) timeOf(keys ...string) time.Time {
	for _, key := range keys {
		if strings.HasSuffix(key, "_date") {
			if date, err := time.Parse("20060102", i.text(key)); err == nil {
				return date
			}
		} else if stamp := i.number(key); stamp > 0 && stamp < 1e11 {
			return time.Unix(int64(stamp), 0).UTC()
		}
	}
	return time.Time{}
}

// ---- Mapping ----

func (i info) isList() bool {
	kind := i.text("_type")
	return kind == "playlist" || kind == "multi_video"
}

// playable reports whether there is anything to download.
func (i info) playable() bool {
	return len(i.objects("formats")) > 0 || i.text("url") != ""
}

func (i info) extractor() string {
	return strings.ToLower(i.text("extractor_key", "ie_key", "extractor"))
}

// media maps a video. asked is the link the user gave, used where the site gives none.
func (i info) media(asked *url.URL) model.Media {
	status := i.liveStatus()
	page := i.pageURL(asked)
	media := model.Media{
		Extractor:   i.extractor(),
		ID:          model.VideoID(i.extractor(), i.text("id"), page.String()),
		URL:         page.String(),
		Site:        siteOf(asked, page),
		Title:       i.text("title", "fulltitle", "id"),
		Description: i.text("description"),
		Channel:     i.text("channel", "uploader", "creator"),
		ChannelID:   i.text("channel_id", "uploader_id"),
		ChannelURL:  i.text("channel_url", "uploader_url"),
		Artist:      strings.Join(i.list("artists"), ", "),
		Album:       i.text("album"),
		Track:       i.text("track"),
		TrackNumber: int(min(i.number("track_number"), math.MaxInt32)),
		Season:      i.episodeNumber("season_number"),
		Episode:     i.episodeNumber("episode_number"),
		IsSpecial:   i.isSpecial(),
		Tags:        i.list("tags"),
		Duration:    i.seconds("duration"),
		PublishedAt: i.timeOf("timestamp", "upload_date", "release_timestamp", "release_date"),
		Kind:        i.kind(status),
		LiveStatus:  status,
		Thumbnail:   i.text("thumbnail"),
		SizeBytes:   i.size(),
		AudioExt:    i.audioExt(),

		IsShort:       i.text("media_type") == "short",
		IsMembersOnly: i.isMembersOnly(),
	}
	if media.Artist == "" {
		media.Artist = i.text("artist")
	}
	if status != model.LiveNone {
		// A stream belongs to the day it ran, not the day it was announced.
		if start := i.timeOf("release_timestamp"); !start.IsZero() {
			media.PublishedAt = start
		}
	}
	if status == model.LiveUpcoming || status == model.LiveNow {
		media.StartsAt = i.timeOf("release_timestamp")
	}
	return media
}

// episodeNumber leaves out numbers no show can have, as a file is named after them.
func (i info) episodeNumber(key string) int {
	number := i.number(key)
	if number < 0 || number > 99999 || number != math.Trunc(number) {
		return 0
	}
	return int(number)
}

// isSpecial reports whether the site says season 0, which number cannot tell from none.
func (i info) isSpecial() bool {
	season, err := strconv.ParseFloat(i.text("season_number"), 64)
	return err == nil && season == 0
}

func (i info) isMembersOnly() bool { return i.text("availability") == "subscriber_only" }

func (i info) liveStatus() model.LiveStatus {
	status := model.LiveStatus(i.text("live_status"))
	switch status {
	case model.LiveUpcoming, model.LiveNow, model.LiveWas, model.LivePost:
		return status
	}
	if live, _ := i["is_live"].(bool); live {
		return model.LiveNow
	}
	if was, _ := i["was_live"].(bool); was {
		return model.LiveWas
	}
	return model.LiveNone
}

// kind counts the replay of a stream as live, so that a rule for streams finds it either way.
func (i info) kind(status model.LiveStatus) model.Kind {
	if status != model.LiveNone {
		return model.KindLive
	}
	formats := i.objects("formats")
	if len(formats) == 0 {
		formats = []info{i}
	}
	hasAudio := false
	for _, format := range formats {
		video, audio := format.text("vcodec"), format.text("acodec")
		switch {
		case video == "none" && audio == "none": // a storyboard image
		case video == "none", video == "" && slices.Contains(audioExtensions, "."+format.text("ext")):
			hasAudio = true
		default:
			return model.KindVideo // sites that omit the codec nearly always mean a video
		}
	}
	if hasAudio {
		return model.KindAudio
	}
	return model.KindVideo
}

// size adds the parts yt-dlp would download, or uses the single file's size.
func (i info) size() int64 {
	var total float64
	for _, part := range i.objects("requested_formats") {
		total += part.number("filesize", "filesize_approx")
	}
	if total == 0 {
		total = i.number("filesize", "filesize_approx")
	}
	return int64(total)
}

// commonAudio are the types --extract-audio leaves as they are, and audioCodecs is what it makes of
// a codec in any other container.
var (
	commonAudio = []string{"m4a", "mp3", "opus", "ogg", "flac", "wav", "mka"}
	audioCodecs = []struct{ prefix, extension string }{
		{"mp4a", "m4a"}, {"aac", "m4a"}, {"alac", "m4a"}, {"opus", "opus"}, {"vorbis", "ogg"}, {"flac", "flac"}, {"mp3", "mp3"},
	}
)

// audioExt predicts the type of an audio-only download, so that its path can be shown beforehand.
func (i info) audioExt() string {
	source := i
	for _, part := range i.objects("requested_formats") {
		if part.text("vcodec") == "none" {
			source = part
		}
	}
	if extension := source.text("ext"); slices.Contains(commonAudio, extension) {
		return extension
	}
	codec := strings.ToLower(source.text("acodec"))
	for _, known := range audioCodecs {
		if strings.HasPrefix(codec, known.prefix) {
			return known.extension
		}
	}
	return ""
}

// pageURL prefers the site's canonical page over the link the user gave.
func (i info) pageURL(asked *url.URL) *url.URL {
	if page, err := ParseURL(i.text("webpage_url", "original_url")); err == nil {
		return page
	}
	return asked
}

// siteOf names the site for rules. It is the canonical page's host, except that a section with
// its own subdomain keeps it: yt-dlp turns music.youtube.com links into www.youtube.com ones, and
// "music.youtube.com → Music" is the first rule people write.
func siteOf(asked, page *url.URL) string {
	site, given := bareHost(page), bareHost(asked)
	if strings.HasSuffix(given, "."+site) {
		return given
	}
	return site
}

func bareHost(link *url.URL) string {
	host := strings.ToLower(link.Hostname())
	for _, prefix := range []string{"www.", "m.", "mobile."} {
		if rest, found := strings.CutPrefix(host, prefix); found && strings.Contains(rest, ".") {
			return rest
		}
	}
	return host
}

// ---- Listings ----

// listing maps a playlist or channel.
func (i info) listing(asked *url.URL) model.Listing {
	page := i.pageURL(asked)
	listing := model.Listing{
		Extractor: i.extractor(),
		ID:        i.text("id"),
		URL:       page.String(),
		Site:      siteOf(asked, page),
		Title:     i.text("title", "id"),
		Channel:   i.text("channel", "uploader", "creator"),
		ChannelID: i.text("channel_id", "uploader_id"),
		Source:    model.SourcePlaylist,
		Thumbnail: i.thumbnail(),
	}
	if i.isChannel() {
		// A handle can change and a tab adds " - Videos", so use the lasting ID and the plain name.
		listing.Source = model.SourceChannel
		listing.ID = i.text("channel_id", "id")
		listing.Title = i.text("channel", "title", "id")
		listing.Poster, listing.Fanart = i.picture("avatar_uncropped"), i.picture("banner_uncropped")
	}
	if listing.ID != "" {
		listing.ID = model.VideoID(listing.Extractor, listing.ID, listing.URL)
	}
	listing.Entries = i.listingEntries(listing.Extractor)
	return listing
}

// listingEntries flattens nested lists, and leaves out what has no link or was listed before.
func (i info) listingEntries(extractor string) []model.ListingEntry {
	var entries []model.ListingEntry
	seen := map[string]bool{}
	for tab, top := range i.objects("entries") {
		members := []info{top}
		if top.isList() {
			members = top.leaves()
		} else {
			tab = -1 // not in a list of its own
		}
		for _, member := range members {
			entry := member.listingEntry()
			entry.Extractor, entry.Tab = cmp.Or(entry.Extractor, extractor), tab+1
			if entry.URL == "" || seen[entry.Key()] {
				continue
			}
			seen[entry.Key()] = true
			entries = append(entries, entry)
		}
	}
	return entries
}

// isChannel recognises a list that is everything one account has published.
func (i info) isChannel() bool {
	id := i.text("id")
	if id != "" && (id == i.text("channel_id") || id == i.text("uploader_id")) {
		return true
	}
	extractor := i.extractor()
	return strings.HasSuffix(extractor, "channel") || strings.HasSuffix(extractor, "user")
}

// leaves flattens nested lists: a YouTube channel is a list of tabs, each a list of videos.
func (i info) leaves() []info {
	var found []info
	for _, entry := range i.objects("entries") {
		if entry.isList() {
			found = append(found, entry.leaves()...)
		} else {
			found = append(found, entry)
		}
	}
	return found
}

func (i info) listingEntry() model.ListingEntry {
	// In a flat listing "url" is the page. In an entry yt-dlp resolved, it is the media file.
	link := i.text("webpage_url")
	if link == "" && !i.resolved() {
		link = i.text("url")
	}
	if page, err := ParseURL(link); err != nil {
		link = ""
	} else {
		link = page.String()
	}
	published := i.timeOf("timestamp", "upload_date", "release_timestamp")
	return model.ListingEntry{
		Extractor: i.extractor(),
		ID:        model.VideoID(i.extractor(), i.text("id", "url"), link),
		URL:       link,
		Title:     i.text("title", "id"),
		Duration:  i.seconds("duration"),
		Thumbnail: i.thumbnail(),

		PublishedAt: published,
		// See approximate_date in probeArgs.
		IsRough:   !published.IsZero() && !i.resolved() && i.extractor() == "youtube",
		Season:    i.episodeNumber("season_number"),
		Episode:   i.episodeNumber("episode_number"),
		IsSpecial: i.isSpecial(),

		// YouTube's lists link to a Short by an address of its own.
		IsShort:       i.extractor() == "youtube" && strings.Contains(link, "/shorts/"),
		LiveStatus:    i.liveStatus(),
		IsMembersOnly: i.isMembersOnly(),
	}
}

// resolved reports whether an entry was fully extracted rather than only listed.
func (i info) resolved() bool {
	kind := i.text("_type")
	return kind == "" || kind == "video"
}

// thumbnail falls back to the last of "thumbnails", which yt-dlp sorts from worst to best.
func (i info) thumbnail() string {
	if thumbnail := i.text("thumbnail"); thumbnail != "" {
		return thumbnail
	}
	if all := i.objects("thumbnails"); len(all) > 0 {
		return all[len(all)-1].text("url")
	}
	return ""
}

// picture returns the address of one of "thumbnails" by its name.
func (i info) picture(name string) string {
	for _, picture := range i.objects("thumbnails") {
		if picture.text("id") == name {
			return picture.text("url")
		}
	}
	return ""
}

// onlyVideo returns the single entry of a page that merely contains a video, such as an article.
// A real channel or playlist with one video so far stays a list, since someone may subscribe to it.
func (i info) onlyVideo() (info, bool) {
	leaves := i.leaves()
	if len(leaves) != 1 {
		return nil, false
	}
	owner, entry := i.extractor(), leaves[0].extractor()
	if owner == "generic" || entry == "" || entry == owner {
		return leaves[0], true
	}
	return nil, false
}

// ArchivedMedia reads only the public description. Download addresses,
// thumbnails, cookies and paths in somebody else's archive are not instructions.
func ArchivedMedia(data []byte) (model.Media, error) {
	if !json.Valid(data) {
		return model.Media{}, fmt.Errorf("invalid JSON")
	}
	i, err := parseInfo(data)
	if err != nil {
		return model.Media{}, err
	}
	if i.text("id") == "" || i.extractor() == "" {
		return model.Media{}, fmt.Errorf("missing site or ID")
	}
	link := i.pageURL(&url.URL{})
	if i.extractor() == "generic" && link.Host == "" {
		return model.Media{}, fmt.Errorf("missing page address")
	}
	m := i.media(link)
	m.Thumbnail, m.ChannelURL, m.AudioExt = "", "", ""
	// A query or fragment may carry a signed address. Keep only the video
	// identifier on YouTube, where it is part of the page address.
	link.Fragment, link.RawFragment = "", ""
	if link.RawQuery != "" {
		if (link.Hostname() == "www.youtube.com" || link.Hostname() == "youtube.com") && link.Query().Get("v") == m.ID {
			link.RawQuery = url.Values{"v": {m.ID}}.Encode()
		} else {
			m.URL = ""
			return m, nil
		}
	}
	m.URL = link.String()
	return m, nil
}
