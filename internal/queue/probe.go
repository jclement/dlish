package queue

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// Probe finds out what a link is, with the current yt-dlp. The caller limits how many run at once.
// A failure is an *ytdlp.Error, ytdlp.ErrBadURL or ytdlp.ErrURLHasPassword.
func (q *Queue) Probe(ctx context.Context, link string) (model.Probe, error) {
	bin, release := q.Versions.Use()
	defer release()
	runner := q.Runner
	runner.Bin = bin.Path
	return q.probeWith(ctx, runner, link)
}

func (q *Queue) probeWith(ctx context.Context, runner ytdlp.Runner, link string) (model.Probe, error) {
	return withCookies(ctx, q, link, func(cookies string) (model.Probe, error) {
		return runner.ProbeWithCookies(ctx, link, cookies)
	})
}

// withCookies runs attempt without cookies, and once more with them only if the site then insists on
// a signed-in account and someone stored one. An account used by a downloader can be banned, so it
// is used for nothing that works without.
func withCookies[T any](ctx context.Context, q *Queue, link string, attempt func(cookies string) (T, error)) (T, error) {
	result, err := attempt("")
	var refused *ytdlp.Error
	if !errors.As(err, &refused) || refused.Class != model.ErrNeedsLogin && refused.Class != model.ErrMembersOnly {
		return result, err
	}
	cookie, found := q.cookiesFor(ctx, link)
	if !found {
		return result, err
	}
	if result, err = attempt(cookie.Path); err == nil {
		if err := q.Store.CookieWorked(ctx, cookie.Site); err != nil {
			slog.Warn("recording that cookies work", "error", err)
		}
	}
	return result, err
}

func (q *Queue) cookiesFor(ctx context.Context, link string) (store.Cookie, bool) {
	parsed, err := ytdlp.ParseURL(link)
	if err != nil {
		return store.Cookie{}, false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "youtu.be" {
		host = "youtube.com" // the one short link whose cookies everyone stores under the long name
	}
	cookies, err := q.Store.ListCookies(ctx)
	if err != nil {
		slog.Error("looking for cookies", "error", err)
	}
	for _, cookie := range cookies {
		if host == cookie.Site || strings.HasSuffix(host, "."+cookie.Site) {
			return cookie, true
		}
	}
	return store.Cookie{}, false
}
