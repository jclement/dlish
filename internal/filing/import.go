package filing

import (
	"encoding/xml"
	"errors"
	"os"
	"path"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// OpenArchive gives the scanner the same mount check as playback.
func OpenArchive(lib model.Library) (*os.Root, error) { return openLibrary(lib) }

// ArchiveName recognises only the forms that go beside a video. Never
// associate a shared poster or a whole show's NFO with one episode.
func ArchiveName(name string) (string, FileKind) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == "" || strings.EqualFold(name, showNFOName) {
		return "", ""
	}
	if ext == ".nfo" {
		return base, FileNFO
	}
	if strings.HasSuffix(name, ".info.json") {
		return strings.TrimSuffix(name, ".info.json"), FileInfo
	}
	kind, _, ok := identify("media" + ext)
	if !ok || kind == FileThumbnail && (strings.EqualFold(base, "poster") || strings.EqualFold(base, "fanart")) {
		return "", ""
	}

	return base, kind
}

// ReadNFO accepts the identity dlish writes, never a provider's movie number.
func ReadNFO(data []byte) (model.Media, error) {
	var n struct {
		XMLName   xml.Name
		Title     string   `xml:"title"`
		Show      string   `xml:"showtitle"`
		Studio    string   `xml:"studio"`
		Plot      string   `xml:"plot"`
		Season    int      `xml:"season"`
		Episode   int      `xml:"episode"`
		Aired     string   `xml:"aired"`
		Premiered string   `xml:"premiered"`
		Tags      []string `xml:"tag"`
		ID        uniqueID `xml:"uniqueid"`
	}
	if xml.Unmarshal(data, &n) != nil || n.ID.Default != "true" || n.ID.Type == "" || n.ID.Value == "" || n.XMLName.Local != "movie" && n.XMLName.Local != "episodedetails" {
		return model.Media{}, errors.New("no dlish identity")
	}
	date, _ := time.Parse(time.DateOnly, firstOf(n.Aired, n.Premiered))
	return model.Media{Extractor: strings.ToLower(n.ID.Type), ID: n.ID.Value, Title: n.Title, Channel: firstOf(n.Show, n.Studio), Description: n.Plot, Tags: n.Tags, PublishedAt: date, Season: n.Season, Episode: n.Episode, Kind: model.KindVideo, LiveStatus: model.LiveNone}, nil
}

// ShowIdentity reads the shared NFO as evidence only. No episode takes
// ownership of this file.
func ShowIdentity(data []byte, extractor string) string {
	var n showNFO
	if xml.Unmarshal(data, &n) != nil || n.UniqueID.Type != "Custom" {
		return ""
	}
	id, ok := strings.CutPrefix(n.UniqueID.Value, extractor+"-")
	if !ok || id == n.Title {
		return ""
	}
	return id
}

func SafeShowFolder(name string) bool {
	return name != "" && len(name) <= 255 && finishSegment(clean(name)) == name
}
