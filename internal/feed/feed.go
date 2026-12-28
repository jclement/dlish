// Package feed reads the small public feed of a YouTube channel: its 15 newest videos in one request,
// where a listing by yt-dlp takes many seconds. The feed is undocumented and may go away, so nothing
// may depend on it alone.
package feed

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const (
	address = "https://www.youtube.com/feeds/videos.xml?channel_id="
	timeout = 30 * time.Second
	// maxBytes is far above a real feed, whose 15 descriptions hold at most 5,000 letters each.
	maxBytes = 2 << 20

	// Size is how many videos a feed holds, if the channel has that many.
	Size = 15
)

// ErrLimited means YouTube asked for fewer requests.
var ErrLimited = errors.New("YouTube asked dlish to slow down")

var (
	channelID = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	videoID   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
)

// IsChannel reports whether an ID is that of a YouTube channel, and so has a feed.
func IsChannel(id string) bool { return channelID.MatchString(id) }

// Reader fetches feeds. Every request goes through the egress proxy.
type Reader struct {
	client  *http.Client
	address string // replaced in tests
}

// New returns a reader that uses the proxy at proxyURL.
func New(proxyURL string) (*Reader, error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return nil, errors.New("the address of the egress proxy cannot be read") // it holds a credential
	}
	return &Reader{address: address, client: &http.Client{Timeout: timeout,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxy), IdleConnTimeout: time.Minute}}}, nil
}

// Read returns a channel's newest videos, newest first, with the same identities a listing gives them.
func (r *Reader) Read(ctx context.Context, channel string) ([]model.ListingEntry, error) {
	if !IsChannel(channel) {
		return nil, fmt.Errorf("%q is not the ID of a YouTube channel", channel)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.address+channel, nil)
	if err != nil {
		return nil, fmt.Errorf("asking for a feed: %w", err)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("asking for a feed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return nil, ErrLimited
	default:
		return nil, fmt.Errorf("asking for a feed: YouTube answered %s", response.Status)
	}
	return parse(io.LimitReader(response.Body, maxBytes))
}

func parse(from io.Reader) ([]model.ListingEntry, error) {
	var found struct {
		XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
		Entries []struct {
			ID        string    `xml:"http://www.youtube.com/xml/schemas/2015 videoId"`
			Title     string    `xml:"http://www.w3.org/2005/Atom title"`
			Published time.Time `xml:"http://www.w3.org/2005/Atom published"`
			Link      struct {
				Address string `xml:"href,attr"`
			} `xml:"http://www.w3.org/2005/Atom link"`
		} `xml:"http://www.w3.org/2005/Atom entry"`
	}
	if err := xml.NewDecoder(from).Decode(&found); err != nil {
		return nil, fmt.Errorf("reading a feed: %w", err)
	}
	var entries []model.ListingEntry
	for _, entry := range found.Entries {
		if !videoID.MatchString(entry.ID) {
			continue
		}
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			title = entry.ID
		}
		entries = append(entries, model.ListingEntry{Extractor: "youtube", ID: entry.ID, Title: title,
			URL: "https://www.youtube.com/watch?v=" + entry.ID, PublishedAt: entry.Published.UTC(),
			IsShort:   strings.Contains(entry.Link.Address, "/shorts/"),
			Thumbnail: "https://i.ytimg.com/vi/" + entry.ID + "/hqdefault.jpg"})
	}
	return entries, nil
}
