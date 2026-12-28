package filing

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var boxingDay = time.Date(2026, 12, 26, 23, 30, 0, 0, time.UTC)

func library(layout model.Layout) model.Library {
	return model.Library{ID: 1, Name: "Test", Layout: layout}
}

func episode() Request {
	return Request{
		Library: library(model.LayoutShow),
		Media: model.Media{Extractor: "youtube", ID: "dQx3", Site: "youtube.com", Title: "Descaling", Channel: "Copper Kettle",
			ChannelID: "UCxxxx", Description: "Vinegar & <patience>", Tags: []string{"kettles"}, PublishedAt: boxingDay},
		Season: 2026, Episode: 122601,
	}
}

func destinations(plan Plan) []string {
	var paths []string
	for _, move := range plan.Moves {
		paths = append(paths, move.To)
	}
	return paths
}

// The trees in docs/design/02, exactly.
func TestLayoutTrees(t *testing.T) {
	song := model.Media{Extractor: "youtube", ID: "p9Rt", Site: "youtube.com", Title: "The Band - Song Title", Channel: "The Band",
		Artist: "The Band", Album: "LP", PublishedAt: boxingDay}
	track := song
	track.ID, track.Track, track.TrackNumber, track.Kind = "u7Yh", "Track", 1, model.KindAudio
	reel := model.Media{Extractor: "youtube", ID: "k2Lm", Site: "youtube.com", Title: "Reel in D", Channel: "Tin Whistle", PublishedAt: boxingDay}
	const show = "Copper Kettle [UCxxxx]/"
	const descaling = show + "Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"

	cases := map[string]struct {
		req    Request
		staged []string
		want   []string
	}{
		"show": {episode(),
			[]string{"media.mkv", "media.info.json", "media.jpg", "media.en.srt", "poster.jpg", "fanart.jpg"},
			[]string{show + "tvshow.nfo", descaling + ".nfo", show + "fanart.jpg", descaling + ".en.srt", descaling + ".info.json",
				descaling + ".jpg", show + "poster.jpg", descaling + ".mkv"}},
		"video": {Request{Library: library(model.LayoutVideo), Media: reel}, nil,
			[]string{"Tin Whistle/2026-12-26 - Reel in D [k2Lm].nfo", "Tin Whistle/2026-12-26 - Reel in D [k2Lm].info.json",
				"Tin Whistle/2026-12-26 - Reel in D [k2Lm].jpg", "Tin Whistle/2026-12-26 - Reel in D [k2Lm].mkv"}},
		"music video": {Request{Library: library(model.LayoutMusicVideo), Media: song}, []string{"media.mkv"},
			[]string{"The Band/Song Title [p9Rt].nfo", "The Band/Song Title [p9Rt].mkv"}},
		"music": {Request{Library: library(model.LayoutMusic), Media: track}, []string{"media.m4a"},
			[]string{"The Band/LP/01 - Track [u7Yh].m4a"}},
		"plain": {Request{Library: library(model.LayoutPlain), Media: reel}, []string{"media.mp4"},
			[]string{"Reel in D [k2Lm].mp4"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plan, err := NewPlan(tc.req, tc.staged)
			if err != nil {
				t.Fatal(err)
			}
			if got := destinations(plan); !slices.Equal(got, tc.want) {
				t.Errorf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(tc.want, "\n  "))
			}
		})
	}
}

func TestPlaylistBecomesTheSeries(t *testing.T) {
	req := episode()
	req.Playlist = &model.Listing{ID: "PLcourse", Title: "Kettle Course", Source: model.SourcePlaylist}
	plan, err := NewPlan(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Kettle Course [PLcourse]/Season 2026/Kettle Course - S2026E122601 - Descaling [dQx3].mkv"; plan.MediaPath() != want {
		t.Errorf("got %q", plan.MediaPath())
	}
	if req.SeriesKey() != "youtube:playlist:PLcourse" || episode().SeriesKey() != "youtube:channel:UCxxxx" {
		t.Errorf("series keys: %q, %q", req.SeriesKey(), episode().SeriesKey())
	}
}

// Media servers read season 0 as specials.
func TestSpecialsHaveTheirOwnSeason(t *testing.T) {
	req := episode()
	req.Season, req.Episode = 0, 3
	plan, err := NewPlan(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Copper Kettle [UCxxxx]/Season 00/Copper Kettle - S00E03 - Descaling [dQx3].mkv"; plan.MediaPath() != want {
		t.Errorf("got %q", plan.MediaPath())
	}
	req.Episode = 0
	if _, err := NewPlan(req, nil); err == nil {
		t.Error("filed without a number")
	}
}

// A renamed channel keeps its folder; only the text inside changes.
func TestShowFolderIsFrozen(t *testing.T) {
	req := episode()
	req.ShowFolder, req.Media.Channel = "Copper Kettle [UCxxxx]", "Steel Kettle"
	plan, err := NewPlan(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Copper Kettle [UCxxxx]/Season 2026/Steel Kettle - S2026E122601 - Descaling [dQx3].mkv"; plan.MediaPath() != want {
		t.Errorf("got %q", plan.MediaPath())
	}
	for _, unsafe := range []string{"../elsewhere", "a/b", ".dlish"} {
		req.ShowFolder = unsafe
		if _, err := NewPlan(req, nil); err == nil {
			t.Errorf("accepted show folder %q", unsafe)
		}
	}
}

func TestNames(t *testing.T) {
	base := func(layout model.Layout, change func(*Request)) string {
		req := episode()
		req.Library.Layout = layout
		change(&req)
		plan, err := NewPlan(req, []string{"media.mkv"})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(plan.MediaPath(), ".mkv")
	}
	cases := []struct{ got, want string }{
		{base(model.LayoutShow, func(r *Request) { r.Media.Channel, r.Media.ChannelID = "", "" }),
			"youtube.com [youtube.com]/Season 2026/youtube.com - S2026E122601 - Descaling [dQx3]"},
		{base(model.LayoutMusic, func(r *Request) {}), "Copper Kettle/Singles/Descaling [dQx3]"},
		{base(model.LayoutMusicVideo, func(r *Request) { r.Media.Title = "Copper Kettle" }),
			"Copper Kettle/2026-12-26 - Copper Kettle [dQx3]"},
		{base(model.LayoutMusicVideo, func(r *Request) { r.Media.Title = "COPPER KETTLE: Whistle" }), "Copper Kettle/Whistle [dQx3]"},
		{base(model.LayoutVideo, func(r *Request) { r.Media.Channel = ".dlish" }), "dlish/2026-12-26 - Descaling [dQx3]"},
		{base(model.LayoutVideo, func(r *Request) { r.Media.PublishedAt, r.AddedAt = time.Time{}, boxingDay.AddDate(0, 0, 1) }),
			"Copper Kettle/2026-12-27 - Descaling [dQx3]"},
		{base(model.LayoutPlain, func(r *Request) { r.Media.Title = "???" }), "Untitled [dQx3]"},
		{base(model.LayoutPlain, func(r *Request) { r.Library.Template = "{playlist}/{title} ({playlist}) [{id}]" }), "Descaling [dQx3]"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
	long := base(model.LayoutShow, func(r *Request) { r.Media.Title = strings.Repeat("語", 200) })
	name := long[strings.LastIndex(long, "/")+1:]
	if len(name) > maxBaseBytes || len(name) < maxBaseBytes-4 || !strings.HasPrefix(name, "Copper Kettle - S2026E122601 - 語") {
		t.Errorf("long title gave %d bytes: %q", len(name), name)
	}
}

func TestOnlyKnownTypesAreFiled(t *testing.T) {
	staged := []string{"media.mkv", "media.en.srt", "media.EN.srt", "media.zh-Hans.vtt", "media.en.desktop", "media.exe", "media.nfo",
		"evil.srt", "media.a b.srt", "other.info.json", "media.f137.mp4", "poster.html", stagedItemNFO}
	plan, err := NewPlan(episode(), staged)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"evil.srt", "media.a b.srt", "media.en.desktop", "media.en.srt", "media.exe", "media.f137.mp4", "media.nfo",
		"other.info.json", "poster.html"}
	if !slices.Equal(plan.Rejected, want) {
		t.Errorf("rejected %q, want %q", plan.Rejected, want)
	}
	if _, err := NewPlan(episode(), []string{"media.jpg"}); !errors.Is(err, ErrNoMedia) {
		t.Errorf("no media: %v", err)
	}
	if _, err := NewPlan(episode(), []string{"media.mkv", "media.mp4"}); err == nil {
		t.Error("two media files were accepted")
	}
}

func TestNFO(t *testing.T) {
	content := func(req Request, from string) string {
		plan, err := NewPlan(req, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, move := range plan.Moves {
			if move.Kind == FileNFO && strings.Contains(strings.ToLower(string(move.content)), "lockdata") {
				t.Errorf("%s contains lockdata", move.To)
			}
			if move.From == from {
				return string(move.content)
			}
		}
		return ""
	}
	const header = `<?xml version="1.0" encoding="UTF-8"?>` + "\n"
	video, musicVideo, music, plain := episode(), episode(), episode(), episode()
	video.Library.Layout, musicVideo.Library.Layout = model.LayoutVideo, model.LayoutMusicVideo
	music.Library.Layout, plain.Library.Layout = model.LayoutMusic, model.LayoutPlain
	musicVideo.Media.Album = "LP"

	cases := map[string]struct{ got, want string }{
		"show": {content(episode(), stagedShowNFO), header + `<tvshow>
  <title>Copper Kettle</title>
  <studio>YouTube</studio>
  <uniqueid type="Custom">youtube-UCxxxx</uniqueid>
</tvshow>
`},
		"episode": {content(episode(), stagedItemNFO), header + `<episodedetails>
  <title>Descaling</title>
  <showtitle>Copper Kettle</showtitle>
  <season>2026</season>
  <episode>122601</episode>
  <aired>2026-12-26</aired>
  <plot>Vinegar &amp; &lt;patience&gt;</plot>
  <tag>kettles</tag>
  <uniqueid type="youtube" default="true">dQx3</uniqueid>
</episodedetails>
`},
		"video": {content(video, stagedItemNFO), header + `<movie>
  <title>Descaling</title>
  <plot>Vinegar &amp; &lt;patience&gt;</plot>
  <premiered>2026-12-26</premiered>
  <studio>Copper Kettle</studio>
  <uniqueid type="youtube" default="true">dQx3</uniqueid>
</movie>
`},
		"music video": {content(musicVideo, stagedItemNFO), header + `<musicvideo>
  <title>Descaling</title>
  <artist>Copper Kettle</artist>
  <album>LP</album>
  <premiered>2026-12-26</premiered>
</musicvideo>
`},
		"music": {content(music, stagedItemNFO), ""},
		"plain": {content(plain, stagedItemNFO), ""},
	}
	for name, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s NFO:\n%s\nwant:\n%s", name, tc.got, tc.want)
		}
	}
}

func TestValidateTemplate(t *testing.T) {
	for _, layout := range []model.Layout{model.LayoutShow, model.LayoutVideo, model.LayoutMusicVideo, model.LayoutMusic, model.LayoutPlain} {
		if err := ValidateTemplate(layout, DefaultTemplate(layout)); err != nil {
			t.Errorf("default for %s: %v", layout, err)
		}
	}
	cases := map[string]struct {
		layout   model.Layout
		template string
		want     string
	}{
		"no ID":            {model.LayoutVideo, "{title}", "must end with [{id}]"},
		"ID not last":      {model.LayoutVideo, "[{id}] {title}", "must end with [{id}]"},
		"unknown token":    {model.LayoutVideo, "{uploader} [{id}]", "not a token"},
		"stray brace":      {model.LayoutVideo, "{title [{id}]", "not part of a token"},
		"absolute":         {model.LayoutVideo, "/etc/{title} [{id}]", "each folder needs a name"},
		"parent":           {model.LayoutVideo, "../{title} [{id}]", "each folder needs a name"},
		"hidden":           {model.LayoutVideo, ".dlish/{title} [{id}]", "each folder needs a name"},
		"forbidden":        {model.LayoutVideo, "a:b/{title} [{id}]", "cannot contain"},
		"show, no episode": {model.LayoutShow, "{channel} [{channel_id}]/{title} [{id}]", "S{year}E{episode}"},
		"show, no folder":  {model.LayoutShow, "S{year}E{episode} [{id}]", "its own folder"},
		"artist first":     {model.LayoutMusicVideo, "{artist}/{artist} - {title} [{id}]", "cannot start with the artist"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateTemplate(tc.layout, tc.template); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
