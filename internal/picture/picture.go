// Package picture fetches pictures from the sites, through the egress proxy.
package picture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	// MaxBytes is the largest picture that is read.
	MaxBytes = 10 << 20

	timeout = 20 * time.Second
	atOnce  = 6
	hops    = 5
)

// types never includes SVG, which can carry scripts. The values are what files of a type are called.
var types = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif"}

// Extension returns the file type of a picture by its content, whatever its site or name says, or "" if
// it is none that dlish handles.
func Extension(content []byte) string { return types[http.DetectContentType(content)] }

// Fetcher fetches pictures.
type Fetcher struct {
	client *http.Client
	places chan struct{}
}

// New returns a fetcher that uses the proxy at proxyURL.
func New(proxyURL string) (*Fetcher, error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return nil, errors.New("the address of the egress proxy cannot be read") // it holds a credential
	}
	return &Fetcher{
		places: make(chan struct{}, atOnce),
		client: &http.Client{
			Timeout:   timeout,
			Transport: &http.Transport{Proxy: http.ProxyURL(proxy), MaxIdleConns: atOnce, IdleConnTimeout: time.Minute},
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) >= hops {
					return errors.New("too many redirects")
				}
				_, err := ytdlp.ParseURL(r.URL.String())
				return err
			},
		},
	}, nil
}

// Fetch returns what is at a link. Whether it is a picture is for Extension to say.
func (f *Fetcher) Fetch(ctx context.Context, link string) ([]byte, error) {
	parsed, err := ytdlp.ParseURL(link)
	if err != nil {
		return nil, err
	}
	select {
	case f.places <- struct{}{}:
		defer func() { <-f.places }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "image/webp,image/png,image/jpeg,image/gif")
	response, err := f.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the site answered %s", response.Status)
	}
	return Read(response.Body)
}

// Read reads a picture that is not too large.
func Read(from io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(from, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > MaxBytes {
		return nil, errors.New("the picture is too large")
	}
	return content, nil
}
