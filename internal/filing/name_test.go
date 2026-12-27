package filing

import (
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/jclement/dlish/internal/model"
)

func TestClean(t *testing.T) {
	cases := map[string]string{
		`AC/DC: live \ loud`: "AC-DC- live - loud",
		`What? "Yes" <b>*|`:  "What Yes b",
		"tab\there\nnew\x00": "tab here new",
		"e\u0301tude":        "\u00e9tude", // NFD becomes NFC
		"  spaced   out  ":   "spaced out",
		"日本語 🎻 Ünïcode":      "日本語 🎻 Ünïcode",
		"bad\xffbytes":       "badbytes",
		"=\"\u0338 composes": "\u2260 composes", // dropping the quote lets the rest combine
	}
	for in, want := range cases {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFinishSegment(t *testing.T) {
	cases := map[string]string{
		"CON": "_CON", "con.txt": "_con.txt", "Lpt1": "_Lpt1", "COM¹": "_COM¹", "Console": "Console",
		"..": "", ".dlish": "dlish", "ends. . ": "ends", "aux .x": "_aux .x",
	}
	for in, want := range cases {
		if got := finishSegment(in); got != want {
			t.Errorf("finishSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTruncateKeepsCharactersWhole(t *testing.T) {
	family := "👩\u200d👩\u200d👧" // 18 bytes, one visible character
	cases := []struct {
		in    string
		limit int
		want  string
	}{
		{"abcdef", 3, "abc"}, {"日本語", 7, "日本"}, {"ab " + family, 15, "ab"}, {"x👍🏽", 6, "x"},
		{"x👍🏽", 9, "x👍🏽"}, {"ne\u0323\u0302", 3, "n"}, {"abc", 0, ""},
	}
	for _, tc := range cases {
		if got := truncate(tc.in, tc.limit); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.limit, got, tc.want)
		}
	}
}

func TestCleanIDStaysUnique(t *testing.T) {
	if got := cleanID("dQx3_-Z"); got != "dQx3_-Z" {
		t.Errorf("ordinary ID changed to %q", got)
	}
	if a, b := cleanID("a/b"), cleanID("a:b"); a == b {
		t.Errorf("two IDs share the name %q", a)
	}
	if a, b := cleanID("."), cleanID(".."); a == "" || a == b || strings.HasPrefix(a, ".") {
		t.Errorf("IDs of dots became %q and %q", a, b)
	}
	long := strings.Repeat("x", 300)
	if a, b := cleanID(long+"1"), cleanID(long+"2"); a == b || len(a) > maxIDBytes {
		t.Errorf("long IDs: %q and %q", a, b)
	}
}

// FuzzPlan throws hostile text at every layout. Whatever a site sends, each path component must be
// safe, within the length limit, and still end with the ID.
func FuzzPlan(f *testing.F) {
	f.Add("Descaling", "Copper Kettle", "dQx3", "UCxxxx", "The Band")
	f.Add("../../etc/passwd", "..", "../x", "/", ".")
	f.Add("CON", "NUL.txt", "aux", "COM1", "lpt9.")
	f.Add(strings.Repeat("🎻", 400), strings.Repeat("語", 400), strings.Repeat("i", 400), "\u202e", "\u0301")
	f.Add("\u0338<\u0338", " . . ", "\xff\xfe", "a\x00b", strings.Repeat("e\u0301", 300))
	f.Add("Metallica", "Metallica", "x", "", "Metallica")
	templates := map[model.Layout][]string{
		model.LayoutShow:       {"", "{channel_id}/S{year}E{episode} {title}{title} {album} {playlist} {artist} {site} [{id}]"},
		model.LayoutVideo:      {"", "{playlist}/{title}/{title} [{id}]"},
		model.LayoutMusicVideo: {"", "{title} [{id}]"},
		model.LayoutMusic:      {""},
		model.LayoutPlain:      {"", "[{id}]"},
	}
	f.Fuzz(func(t *testing.T, title, channel, id, channelID, artist string) {
		if id == "" {
			return
		}
		for layout, choices := range templates {
			for _, template := range choices {
				req := Request{
					Library: model.Library{Layout: layout, Template: template},
					Media: model.Media{Extractor: "youtube", ID: id, Site: "youtube.com", Title: title, Channel: channel,
						ChannelID: channelID, Artist: artist, Album: channel, TrackNumber: 1},
					Season: 2026, Episode: 122601, AddedAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
				}
				for _, note := range []string{"", "youtube.com 1a2b3c4d"} {
					plan, err := newPlan(req, expectedFiles(req.Media), note)
					if err != nil {
						t.Fatalf("%s: %v", layout, err)
					}
					checkPlan(t, req, plan)
				}
				for _, folder := range req.ShowFolders() {
					if layout == model.LayoutShow {
						checkComponent(t, folder)
					}
				}
			}
		}
	})
}

func checkPlan(t *testing.T, req Request, plan Plan) {
	t.Helper()
	seen := map[string]bool{}
	for _, move := range plan.Moves {
		if seen[foldKey(move.To)] {
			t.Fatalf("two files share %q", move.To)
		}
		seen[foldKey(move.To)] = true
		for _, component := range strings.Split(move.To, "/") {
			checkComponent(t, component)
		}
	}
	file := plan.MediaPath()[strings.LastIndex(plan.MediaPath(), "/")+1:]
	base, _, _ := cutLast(file, ".")
	if len(base) > maxBaseBytes || !strings.HasSuffix(base, "["+cleanID(req.Media.ID)+"]") {
		t.Fatalf("base name %q (%d bytes)", base, len(base))
	}
	if req.Library.Layout == model.LayoutMusicVideo && hasPrefixFold(file, req.values()["artist"]) {
		t.Fatalf("music video %q starts with the artist", file)
	}
}

func checkComponent(t *testing.T, name string) {
	t.Helper()
	switch {
	case name == "" || len(name) > 255 || !utf8.ValidString(name) || !norm.NFC.IsNormalString(name):
		t.Fatalf("component %q: empty, too long or not normal UTF-8", name)
	case strings.ContainsAny(name, `/\:*?"<>|`) || strings.ContainsFunc(name, unicode.IsControl):
		t.Fatalf("component %q has a forbidden character", name)
	case strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Trim(name, " ") != name:
		t.Fatalf("component %q starts or ends badly", name)
	case windowsDevice.MatchString(name):
		t.Fatalf("component %q is a Windows device", name)
	}
}
