package ytdlp

import (
	"errors"
	"net/url"
	"strings"
)

// ErrBadURL is returned for anything that is not a plain web link. Its text is fit to show.
var ErrBadURL = errors.New("that is not a web link: it must start with http:// or https:// and name a site")

// ErrURLHasPassword is returned for links such as https://user:secret@host/. dlish stores and
// shows links, so it will not take one that carries a password.
var ErrURLHasPassword = errors.New("that link contains a user name or password: remove it and use cookies instead")

// ParseURL accepts an http or https link with a host and nothing else. Every URL given to yt-dlp
// passes through here.
func ParseURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, ErrBadURL // the parse error would quote the link, password included
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return nil, ErrBadURL
	}
	if parsed.User != nil {
		return nil, ErrURLHasPassword
	}
	// yt-dlp reads instructions for its extractors, headers included, from this fragment.
	if strings.Contains(parsed.Fragment, "__youtubedl_smuggle") {
		return nil, ErrBadURL
	}
	return parsed, nil
}
