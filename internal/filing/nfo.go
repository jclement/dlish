// NFO files, which carry metadata to Jellyfin, Kodi and Plex.
//
// Never write <lockdata>. It looks like the way to stop wrong matches, but every episode added
// later to a locked show inherits the lock and never reads its own NFO, and a rescan does not
// repair it (tested against Jellyfin 12.4; docs/design/02, section 2).
package filing

import (
	"encoding/xml"
	"fmt"
	"strings"
)

type uniqueID struct {
	Type    string `xml:"type,attr"`
	Default string `xml:"default,attr,omitempty"`
	Value   string `xml:",chardata"`
}

type showNFO struct {
	XMLName  xml.Name `xml:"tvshow"`
	Title    string   `xml:"title"`
	Studio   string   `xml:"studio,omitempty"`
	UniqueID uniqueID `xml:"uniqueid"`
}

type episodeNFO struct {
	XMLName   xml.Name `xml:"episodedetails"`
	Title     string   `xml:"title"`
	ShowTitle string   `xml:"showtitle"`
	Season    int      `xml:"season"`
	Episode   int      `xml:"episode"`
	Aired     string   `xml:"aired"`
	Plot      string   `xml:"plot,omitempty"`
	Tags      []string `xml:"tag"`
	UniqueID  uniqueID `xml:"uniqueid"`
}

type movieNFO struct {
	XMLName   xml.Name `xml:"movie"`
	Title     string   `xml:"title"`
	Plot      string   `xml:"plot,omitempty"`
	Premiered string   `xml:"premiered"`
	Studio    string   `xml:"studio,omitempty"`
	UniqueID  uniqueID `xml:"uniqueid"`
}

type musicVideoNFO struct {
	XMLName   xml.Name `xml:"musicvideo"`
	Title     string   `xml:"title"`
	Artist    string   `xml:"artist"`
	Album     string   `xml:"album,omitempty"`
	Premiered string   `xml:"premiered"`
}

func encodeNFO(document any) ([]byte, error) {
	body, err := xml.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding NFO: %w", err)
	}
	return []byte(xml.Header + string(body) + "\n"), nil
}

// siteNames spells the sites whose brand differs from their host. Others show their host.
var siteNames = map[string]string{
	"youtube.com": "YouTube", "music.youtube.com": "YouTube Music", "vimeo.com": "Vimeo", "twitch.tv": "Twitch",
}

func siteName(site string) string {
	if name := siteNames[strings.ToLower(site)]; name != "" {
		return name
	}
	return site
}
