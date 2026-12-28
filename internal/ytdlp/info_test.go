package ytdlp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func mustParse(t *testing.T, text string) info {
	t.Helper()
	parsed, err := parseInfo([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func mediaFrom(t *testing.T, asked, text string) model.Media {
	t.Helper()
	link, err := ParseURL(asked)
	if err != nil {
		t.Fatal(err)
	}
	return mustParse(t, text).media(link)
}

func TestMediaFromCompleteInfo(t *testing.T) {
	got := mediaFrom(t, "https://youtu.be/dQx3", `{
		"extractor_key": "Youtube", "id": "dQx3", "webpage_url": "https://www.youtube.com/watch?v=dQx3",
		"title": "Descaling", "description": "How to.", "channel": "Copper Kettle", "channel_id": "UCxxxx",
		"channel_url": "https://www.youtube.com/channel/UCxxxx", "tags": ["tea", 7, null], "duration": 61.5,
		"timestamp": 1766750400, "upload_date": "20250101", "thumbnail": "https://i.test/a.jpg",
		"artists": ["A", "B"], "album": "LP", "track": "Song", "track_number": 3,
		"formats": [{"vcodec": "avc1", "acodec": "none"}, {"vcodec": "none", "acodec": "opus"}],
		"requested_formats": [{"filesize": 1000}, {"filesize_approx": 200.7, "vcodec": "none", "acodec": "opus", "ext": "webm"}]}`)
	want := model.Media{
		Extractor: "youtube", ID: "dQx3", URL: "https://www.youtube.com/watch?v=dQx3", Site: "youtube.com",
		Title: "Descaling", Description: "How to.", Channel: "Copper Kettle", ChannelID: "UCxxxx",
		ChannelURL: "https://www.youtube.com/channel/UCxxxx", Artist: "A, B", Album: "LP", Track: "Song",
		TrackNumber: 3, Tags: []string{"tea", "7"}, Duration: 61500 * time.Millisecond,
		PublishedAt: time.Date(2025, 12, 26, 12, 0, 0, 0, time.UTC), Kind: model.KindVideo,
		LiveStatus: model.LiveNone, Thumbnail: "https://i.test/a.jpg", SizeBytes: 1200,
		AudioExt: "opus",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestAudioExtPredictsExtractAudio(t *testing.T) {
	for text, want := range map[string]string{
		`{"ext": "mp4", "vcodec": "avc1", "acodec": "mp4a.40.2"}`: "m4a",
		`{"ext": "mp3", "vcodec": "none"}`:                        "mp3",
		`{"ext": "webm", "acodec": "vorbis"}`:                     "ogg",
		`{"ext": "mp4", "acodec": "none"}`:                        "",
	} {
		if got := mustParse(t, text).audioExt(); got != want {
			t.Errorf("%s gives %q, want %q", text, got, want)
		}
	}
}

// Every field here is missing, null or of the wrong type on some site.
func TestMediaToleratesBadFields(t *testing.T) {
	got := mediaFrom(t, "https://www.example.test/v/1", `{
		"extractor": "Example:Clip", "id": 12345678901234567890, "title": null, "uploader": "Someone",
		"uploader_id": 42, "duration": "93.0", "upload_date": "20251226", "timestamp": "soon",
		"tags": "tea", "artist": "Solo", "track_number": "2", "filesize": -5, "thumbnail": false,
		"channel": {"name": "x"}, "webpage_url": "not a link", "formats": "none", "live_status": "bogus"}`)
	want := model.Media{
		Extractor: "example:clip", ID: "12345678901234567890", URL: "https://www.example.test/v/1",
		Site: "example.test", Title: "12345678901234567890", Channel: "Someone", ChannelID: "42",
		Artist: "Solo", TrackNumber: 2, Tags: []string{"tea"}, Duration: 93 * time.Second,
		PublishedAt: time.Date(2025, 12, 26, 0, 0, 0, 0, time.UTC),
		Kind:        model.KindVideo, LiveStatus: model.LiveNone,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	extreme := mediaFrom(t, "https://e.test/", `{"duration": 1e300, "timestamp": 1e300, "filesize": 1e300, "track_number": 1e18}`)
	if extreme.Duration != 0 || !extreme.PublishedAt.IsZero() || extreme.SizeBytes != 0 {
		t.Errorf("absurd numbers were kept: %+v", extreme)
	}
}

func TestLiveMedia(t *testing.T) {
	upcoming := mediaFrom(t, "https://e.test/", `{"live_status": "is_upcoming", "release_timestamp": 1766750400, "timestamp": 1766000000}`)
	start := time.Unix(1766750400, 0).UTC()
	if upcoming.Kind != model.KindLive || !upcoming.StartsAt.Equal(start) {
		t.Errorf("upcoming: %+v", upcoming)
	}
	replay := mediaFrom(t, "https://e.test/", `{"live_status": "was_live", "release_timestamp": 1766750400, "timestamp": 1766000000}`)
	if replay.Kind != model.KindLive || !replay.PublishedAt.Equal(start) || !replay.StartsAt.IsZero() {
		t.Errorf("replay: %+v", replay)
	}
	if now := mediaFrom(t, "https://e.test/", `{"is_live": true}`); now.LiveStatus != model.LiveNow {
		t.Errorf("is_live alone gave %s", now.LiveStatus)
	}
}

func TestKindOfAudio(t *testing.T) {
	for formats, want := range map[string]model.Kind{
		`[{"vcodec": "none", "acodec": "mp3"}]`: model.KindAudio,
		`[{"ext": "mp3"}]`:                      model.KindAudio,
		`[{"ext": "mp4"}]`:                      model.KindVideo,
		`[{"vcodec": "none", "acodec": "none"}, {"vcodec": "none", "acodec": "aac"}]`: model.KindAudio,
		`[{"vcodec": "none", "acodec": "aac"}, {"vcodec": "vp9"}]`:                    model.KindVideo,
		`[]`: model.KindVideo,
	} {
		if got := mediaFrom(t, "https://e.test/", `{"formats": `+formats+`}`).Kind; got != want {
			t.Errorf("%s: %s, want %s", formats, got, want)
		}
	}
}

func TestSiteKeepsMeaningfulSubdomain(t *testing.T) {
	const page = `{"webpage_url": "https://www.youtube.com/watch?v=1"}`
	for asked, want := range map[string]string{
		"https://music.youtube.com/watch?v=1": "music.youtube.com",
		"https://m.youtube.com/watch?v=1":     "youtube.com",
		"https://youtu.be/1":                  "youtube.com",
		"https://notyoutube.com/1":            "youtube.com",
	} {
		if got := mediaFrom(t, asked, page).Site; got != want {
			t.Errorf("%s: site %q, want %q", asked, got, want)
		}
	}
}

const channelJSON = `{"_type": "playlist", "extractor_key": "YoutubeTab", "id": "@kettle", "uploader_id": "@kettle",
	"channel_id": "UCxxxx", "channel": "Copper Kettle", "title": "Copper Kettle - Home",
	"webpage_url": "https://www.youtube.com/@kettle", "thumbnails": [{"url": "https://i.test/s"}, {"url": "https://i.test/p", "id": "avatar_uncropped"},
		{"url": "https://i.test/f", "id": "banner_uncropped"}, {"url": "https://i.test/l"}],
	"entries": [
		{"_type": "playlist", "entries": [
			{"_type": "url", "ie_key": "Youtube", "id": "a", "url": "https://www.youtube.com/watch?v=a", "title": "A", "duration": 60},
			{"_type": "url", "ie_key": "Youtube", "id": "b", "url": "https://www.youtube.com/shorts/b", "title": null}]},
		{"_type": "playlist", "entries": [
			{"_type": "url", "ie_key": "Youtube", "id": "a", "url": "https://www.youtube.com/watch?v=a", "title": "A"},
			{"_type": "url", "ie_key": "Youtube", "id": "x", "url": "file:///etc/passwd"}, null]}]}`

func TestListingEntryDetails(t *testing.T) {
	stamp := time.Unix(1766750400, 0).UTC()
	for _, test := range []struct {
		json    string
		rough   bool
		season  int
		episode int
	}{
		{`{"_type": "url", "ie_key": "Youtube", "id": "a", "url": "https://www.youtube.com/watch?v=a", "timestamp": 1766750400}`, true, 0, 0},
		{`{"_type": "url", "ie_key": "Series", "id": "a", "url": "https://series.test/a", "timestamp": 1766750400, "season_number": 2, "episode_number": 7}`, false, 2, 7},
		{`{"_type": "url", "ie_key": "Series", "id": "a", "url": "https://series.test/a", "timestamp": 1766750400, "season_number": -1, "episode_number": 1e9}`, false, 0, 0},
	} {
		got := mustParse(t, test.json).listingEntry()
		if !got.PublishedAt.Equal(stamp) || got.IsRough != test.rough || got.Season != test.season || got.Episode != test.episode {
			t.Errorf("%s: %+v", test.json, got)
		}
	}
}

func TestWhatSkipsGoBy(t *testing.T) {
	entry := mustParse(t, `{"_type": "url", "ie_key": "Youtube", "id": "a", "url": "https://www.youtube.com/watch?v=a",
		"live_status": "was_live", "availability": "subscriber_only"}`).listingEntry()
	if entry.LiveStatus != model.LiveWas || !entry.IsMembersOnly || entry.IsShort {
		t.Errorf("entry: %+v", entry)
	}
	media := mediaFrom(t, "https://www.youtube.com/watch?v=a", `{"media_type": "short", "availability": "public"}`)
	if !media.IsShort || media.IsMembersOnly {
		t.Errorf("media: %+v", media)
	}
}

func TestChannelListing(t *testing.T) {
	asked, _ := ParseURL("https://www.youtube.com/@kettle")
	got := mustParse(t, channelJSON).listing(asked)
	want := model.Listing{
		Extractor: "youtubetab", ID: "UCxxxx", URL: "https://www.youtube.com/@kettle", Site: "youtube.com",
		Title: "Copper Kettle", Channel: "Copper Kettle", ChannelID: "UCxxxx", Source: model.SourceChannel,
		Thumbnail: "https://i.test/l", Poster: "https://i.test/p", Fanart: "https://i.test/f",
		Entries: []model.ListingEntry{
			{Extractor: "youtube", ID: "a", URL: "https://www.youtube.com/watch?v=a", Title: "A", Duration: time.Minute, Tab: 1, LiveStatus: model.LiveNone},
			{Extractor: "youtube", ID: "b", URL: "https://www.youtube.com/shorts/b", Title: "b", Tab: 1, LiveStatus: model.LiveNone, IsShort: true},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	playlist := mustParse(t, `{"_type": "playlist", "extractor_key": "YoutubeTab", "id": "PL1", "channel_id": "UCxxxx", "title": "Tea"}`)
	if got := playlist.listing(asked); got.Source != model.SourcePlaylist || got.ID != "PL1" || got.Title != "Tea" {
		t.Errorf("playlist: %+v", got)
	}
}

// Two sites' "videos" must not be one show, while the lasting IDs of real extractors stay as they are.
func TestPlainListsHaveTheirOwnIDs(t *testing.T) {
	id := func(extractor, page string) string {
		asked, err := ParseURL(page)
		if err != nil {
			t.Fatal(err)
		}
		return info{"_type": "playlist", "id": "videos", "extractor_key": extractor, "webpage_url": page}.listing(asked).ID
	}
	one := id("Generic", "https://one.test/videos")
	if one == id("Generic", "https://two.test/videos") || one != id("Generic", "https://one.test/videos") {
		t.Errorf("the ID %q is shared or changes", one)
	}
	if got := id("Example", "https://one.test/videos"); got != "videos" {
		t.Errorf("a site with its own extractor got %q", got)
	}
}

func TestSeasonZeroIsSpecials(t *testing.T) {
	for _, test := range []struct {
		found     string
		season    int
		isSpecial bool
	}{
		{`{"season_number": 0, "episode_number": 2}`, 0, true},
		{`{"season_number": 3, "episode_number": 2}`, 3, false},
		{`{"season_number": null, "episode_number": 2}`, 0, false},
	} {
		asked, _ := ParseURL("https://one.test/a")
		found := mustParse(t, test.found)
		media, entry := found.media(asked), found.listingEntry()
		if media.Season != test.season || media.IsSpecial != test.isSpecial || entry.IsSpecial != test.isSpecial || media.Episode != 2 {
			t.Errorf("%v: %+v, %+v", test.found, media, entry)
		}
	}
}

func TestScrubInfo(t *testing.T) {
	clean, err := scrubInfo([]byte(`{
		"id": 12345678901234567890, "title": "A & B", "webpage_url": "https://e.test/v",
		"url": "https://cdn.test/v.mp4?sig=SECRET", "http_headers": {"Cookie": "SECRET"}, "cookies": "SECRET",
		"formats": [{"format_id": "18", "height": 360, "url": "https://cdn.test/?sig=SECRET", "cookies": "SECRET",
			"some_new_field": "SECRET", "fragments": [{"url": "SECRET"}]}, "https://cdn.test/?sig=SECRET"],
		"requested_formats": [{"url": "SECRET"}], "requested_downloads": [{"url": "SECRET"}],
		"subtitles": {"en": [{"url": "SECRET"}]}, "automatic_captions": {"en": [{"url": "SECRET"}]},
		"manifest_url": "SECRET", "__internal": "SECRET", "nested": [{"deep": {"Cookies": "SECRET"}}],
		"chapters": [{"title": "One", "start_time": 0}], "thumbnails": [{"url": "https://i.test/a.jpg"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(clean), "SECRET") {
		t.Errorf("a secret survived: %s", clean)
	}
	var kept map[string]json.RawMessage
	if err := json.Unmarshal(clean, &kept); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"id": "12345678901234567890", "title": `"A & B"`, "formats": `[{"format_id":"18","height":360}]`,
		"chapters": `[{"start_time":0,"title":"One"}]`, "thumbnails": `[{"url":"https://i.test/a.jpg"}]`,
	} {
		if string(kept[key]) != want {
			t.Errorf("%s = %s, want %s", key, kept[key], want)
		}
	}
}

// yt-dlp's ID of a plain link is only the last part of its address.
func TestPlainLinksHaveTheirOwnIDs(t *testing.T) {
	id := func(page string) string {
		found := info{"id": "video", "extractor_key": "Generic", "webpage_url": page}
		asked, err := ParseURL(page)
		if err != nil {
			t.Fatal(err)
		}
		media, entry := found.media(asked), found.listingEntry()
		if media.ID != entry.ID {
			t.Errorf("%s is %q alone and %q in a list", page, media.ID, entry.ID)
		}
		return media.ID
	}
	one := id("http://one.test/clips/video.mp4")
	if one == id("http://two.test/clips/video.mp4") || one == id("http://one.test/clips/video.mp4?v=2") {
		t.Errorf("different links share the ID %q", one)
	}
	if one != id("http://one.test/clips/video.mp4") {
		t.Error("the ID of a link changes")
	}
	own := info{"id": "video", "extractor_key": "Example", "webpage_url": "http://one.test/"}
	if got := own.listingEntry().ID; got != "video" {
		t.Errorf("a site with its own extractor got %q", got)
	}
}
