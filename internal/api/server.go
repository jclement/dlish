package api

import (
	"context"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/picture"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

// Config is what the server needs. All of it is required except SuppressAuth.
type Config struct {
	Store    *store.Store
	Queue    *queue.Queue
	Versions interface {
		Status() updater.Status
		SetChannel(channel updater.Channel) error
	}
	Proxy interface {
		URL() string
		SetAllow(allow []netip.Prefix)
	}
	Web       fs.FS  // the built interface, with index.html at its root
	ConfigDir string // for cookies, the export and converted video
	Player    playback.Tools
	Version   string
	// SuppressAuth signs everyone in. For development, and only on a loopback address.
	SuppressAuth bool
}

// Server answers HTTP. Create one with New and keep Run going while it is in use.
type Server struct {
	Config
	hub      *hub
	lookups  *lookups
	logins   *loginLimit
	pictures *picture.Fetcher
	player   *player
	origins  *http.CrossOriginProtection
	export   exporter
	imports  importList
	searches chan struct{} // holds one for each search that runs
}

// New prepares a server.
func New(cfg Config) (*Server, error) {
	pictures, err := picture.New(cfg.Proxy.URL())
	if err != nil {
		return nil, err
	}
	player, err := newPlayer(cfg.Player, filepath.Join(cfg.ConfigDir, filepath.FromSlash(playFolder)))
	if err != nil {
		return nil, err
	}
	return &Server{
		Config: cfg, hub: newHub(), lookups: newLookups(cfg.Queue.Probe), logins: newLoginLimit(),
		pictures: pictures, player: player, origins: http.NewCrossOriginProtection(),
		searches: make(chan struct{}, searchesAtOnce),
	}, nil
}

// Run feeds the event streams until ctx ends, then closes them, so that the HTTP server can stop.
func (s *Server) Run(ctx context.Context) {
	s.writeExport(ctx)
	stopped := make(chan struct{})
	go func() { s.sendNotifications(ctx); close(stopped) }()
	s.feedEvents(ctx)
	<-stopped
	s.player.converter.Close()
	s.imports.stop()
	s.lookups.stop()
	s.hub.close()
}

// ---- Routes ----

// answer handles a request. Its result becomes "data", or its error the "error" of the envelope.
type answer func(w http.ResponseWriter, r *http.Request) (any, error)

// route is one line of docs/api.md. Exactly one of answer and raw is set.
type route struct {
	method, path string
	open         bool // works without a session
	plainText    bool // takes text instead of JSON
	answer       answer
	raw          http.HandlerFunc // writes its own response
}

const prefix = "/api/v1"

// routes is the whole API. The tests walk it, so a new route cannot miss its sign-in check.
func (s *Server) routes() []route {
	return []route{
		{method: "GET", path: "/health", open: true, answer: s.getHealth},
		{method: "GET", path: "/session", open: true, answer: s.getSession},
		{method: "POST", path: "/setup", open: true, answer: s.postSetup},
		{method: "POST", path: "/session", open: true, answer: s.postSession},
		{method: "DELETE", path: "/session", answer: s.deleteSession},
		{method: "GET", path: "/status", answer: s.getStatus},
		{method: "GET", path: "/events", raw: s.getEvents},

		{method: "POST", path: "/imports", answer: s.scanImport},
		{method: "GET", path: "/imports/{id}", answer: s.getImport},
		{method: "POST", path: "/imports/{id}", answer: s.saveImport},
		{method: "DELETE", path: "/imports/{id}", answer: s.stopImport},
		{method: "POST", path: "/lookup", answer: s.postLookup},
		{method: "POST", path: "/lookup/{id}/preview", answer: s.postPreview},
		{method: "GET", path: "/lookup/{id}/entries", answer: s.getEntries},
		{method: "GET", path: "/thumbnails/{id}", raw: s.getThumbnail},

		{method: "GET", path: "/home", answer: s.getHome},
		{method: "GET", path: "/items", answer: s.getItems},
		{method: "POST", path: "/items", answer: s.postItem},
		{method: "GET", path: "/items/{id}", answer: s.getItem},
		{method: "DELETE", path: "/items/{id}", answer: s.deleteItem},
		{method: "GET", path: "/items/{id}/delete-preview", answer: s.getDeletePreview},
		{method: "POST", path: "/items/{id}/missing", answer: s.postMissing},
		{method: "POST", path: "/items/{id}/subtitles", answer: s.postSubtitles},
		{method: "POST", path: "/jobs/{id}/retry", answer: s.postRetry},
		{method: "POST", path: "/jobs/{id}/stop", answer: s.postStop},
		{method: "POST", path: "/jobs/{id}/cancel", answer: s.postCancel},
		{method: "POST", path: "/sites/{site}/retry", answer: s.postSignInRetry},
		{method: "POST", path: "/queue/pause", answer: s.postPause},
		{method: "POST", path: "/queue/resume", answer: s.postResume},

		{method: "GET", path: "/watch", answer: s.getWatchFront},
		{method: "GET", path: "/groups", answer: s.getGroups},
		{method: "POST", path: "/groups", answer: s.saveGroup},
		{method: "PUT", path: "/groups/{id}", answer: s.saveGroup},
		{method: "PUT", path: "/groups/order", answer: s.orderGroups},
		{method: "DELETE", path: "/groups/{id}", answer: s.deleteGroup},
		{method: "PUT", path: "/watch/sort", answer: s.sortWatch},
		{method: "GET", path: "/watch/cards", answer: s.getWatchCards},
		{method: "GET", path: "/watch/search", answer: s.getSearch},
		{method: "PUT", path: "/watch/watched", answer: s.putWatched},
		{method: "GET", path: "/shows", answer: s.getShow},
		{method: "GET", path: "/shows/artwork", raw: s.getArtwork},
		{method: "GET", path: "/items/{id}/playback", answer: s.getPlayback},
		{method: "PUT", path: "/items/{id}/progress", answer: s.putProgress},
		{method: "GET", path: "/items/{id}/file", raw: s.getFile},
		{method: "GET", path: "/items/{id}/remux/{piece}", raw: s.getRemux},
		{method: "GET", path: "/items/{id}/convert/{viewer}/{piece}", raw: s.getConverted},
		{method: "DELETE", path: "/items/{id}/convert/{viewer}", answer: s.deleteConversion},
		{method: "GET", path: "/items/{id}/captions/{name}", raw: s.getCaptions},

		{method: "POST", path: "/shows", answer: s.postShow},
		{method: "GET", path: "/subscriptions", answer: s.getSubscriptions},
		{method: "GET", path: "/subscriptions/{id}", answer: s.getSubscription},
		{method: "PUT", path: "/subscriptions/{id}", answer: s.putSubscription},
		{method: "DELETE", path: "/subscriptions/{id}", answer: s.deleteSubscription},
		{method: "POST", path: "/subscriptions/{id}/check", answer: s.postCheck},
		{method: "POST", path: "/subscriptions/{id}/keep-preview", answer: s.postKeepPreview},
		{method: "POST", path: "/subscriptions/{id}/subtitles", answer: s.postShowSubtitles},

		{method: "POST", path: "/move-preview", answer: s.postMovePreview},
		{method: "POST", path: "/moves", answer: s.postMove},
		{method: "POST", path: "/moves/retry", answer: s.retryMoves},
		{method: "POST", path: "/moves/give-up", answer: s.giveUpMoves},
		{method: "POST", path: "/moves/stop", answer: s.stopMove},
		{method: "DELETE", path: "/moves", answer: s.forgetMove},
		{method: "POST", path: "/delete-preview", answer: s.postDeletePreview},
		{method: "POST", path: "/deletions", answer: s.postDeletion},
		{method: "POST", path: "/deletions/stop", answer: s.postDeletionStop},
		{method: "DELETE", path: "/deletions", answer: s.deleteDeletion},

		{method: "GET", path: "/libraries", answer: s.getLibraries},
		{method: "POST", path: "/libraries", answer: s.postLibrary},
		{method: "PUT", path: "/libraries/{id}", answer: s.putLibrary},
		{method: "DELETE", path: "/libraries/{id}", answer: s.deleteLibrary},
		{method: "POST", path: "/libraries/{id}/default", answer: s.postDefaultLibrary},
		{method: "POST", path: "/libraries/{id}/subtitles", answer: s.postLibrarySubtitles},
		{method: "GET", path: "/rules", answer: s.getRules},
		{method: "POST", path: "/rules", answer: s.postRule},
		{method: "PUT", path: "/rules/order", answer: s.putRuleOrder},
		{method: "PUT", path: "/rules/{id}", answer: s.putRule},
		{method: "DELETE", path: "/rules/{id}", answer: s.deleteRule},
		{method: "GET", path: "/profiles", answer: s.getProfiles},
		{method: "POST", path: "/profiles", answer: s.postProfile},
		{method: "PUT", path: "/profiles/{id}", answer: s.putProfile},
		{method: "DELETE", path: "/profiles/{id}", answer: s.deleteProfile},

		{method: "GET", path: "/notifications", answer: s.notifications},
		{method: "PUT", path: "/notifications", answer: s.notifications},
		{method: "DELETE", path: "/notifications", answer: s.notifications},
		{method: "POST", path: "/notifications/test", answer: s.testNotification},
		{method: "GET", path: "/settings", answer: s.getSettings},
		{method: "PUT", path: "/settings", answer: s.putSettings},
		{method: "GET", path: "/cookies", answer: s.getCookies},
		{method: "PUT", path: "/cookies/{site}", plainText: true, answer: s.putCookies},
		{method: "DELETE", path: "/cookies/{site}", answer: s.deleteCookies},
		{method: "POST", path: "/ytdlp/update", answer: s.postUpdate},
		{method: "POST", path: "/ytdlp/rollback", answer: s.postRollback},
	}
}

// Handler serves the API and the web app.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.Handle(route.method+" "+prefix+route.path, s.guard(route))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, notFound("dlish has no such address."))
	})
	mux.Handle("/", webApp(s.Web))
	return s.protect(mux)
}

// ---- Protection ----

const (
	readLimit  = 30 * time.Second // to receive a request's body
	writeLimit = time.Minute      // to answer; routes that need longer say so themselves
	// maxBody is far above any real request but the largest cookie file.
	maxBody = 1 << 20
)

// contentPolicy lets the page load only its own files. Styles set by script are not affected. A player
// that puts a video together from pieces gives it to the browser as a blob, which only the page can make.
const contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; media-src 'self' blob:; " +
	"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// protect applies to every request, the web app's files included.
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", contentPolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "same-origin")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		header.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")

		// Deadlines belong to the connection and outlive a request, so each request sets its own.
		setDeadlines(w, writeLimit)
		if r.Body != nil && r.Body != http.NoBody {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(readLimit))
			limit := int64(maxBody)
			if r.URL.Path == prefix+"/watch/sort" {
				limit = 8 << 20
			} // Undo for a whole show includes the former times.
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		// Without sign-in, a page elsewhere could point its own name at 127.0.0.1 and use dlish as if
		// it were its own site. The name gives it away.
		if s.SuppressAuth && !isLoopbackHost(r.Host) {
			writeError(w, &failure{http.StatusForbidden, Error{Code: codeUnauthorized,
				Message: "With SUPPRESS_AUTH, dlish only answers at localhost or 127.0.0.1."}})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setDeadlines gives the response this long, and lifts the limit on reading. Zero means no limit.
func setDeadlines(w http.ResponseWriter, write time.Duration) {
	control, until := http.NewResponseController(w), time.Time{}
	if write > 0 {
		until = time.Now().Add(write)
	}
	// Only a test's recorder lacks deadlines.
	_ = control.SetReadDeadline(time.Time{})
	_ = control.SetWriteDeadline(until)
}

func isLoopbackHost(hostPort string) bool {
	host := hostPort
	if name, _, err := net.SplitHostPort(hostPort); err == nil {
		host = name
	}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return strings.EqualFold(host, "localhost") || err == nil && address.IsLoopback()
}

// guard checks one API request before its handler sees it.
func (s *Server) guard(route route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if err := s.check(route, r); err != nil {
			writeError(w, err)
			return
		}
		if route.raw != nil {
			route.raw(w, r)
			return
		}
		data, err := route.answer(w, r)
		if err != nil {
			writeError(w, err)
			return
		}
		writeData(w, data)
	})
}

func (s *Server) check(route route, r *http.Request) error {
	if !slices.Contains([]string{http.MethodGet, http.MethodHead}, r.Method) {
		if err := s.origins.Check(r); err != nil {
			slog.Warn("refused a request from another site", "path", r.URL.Path, "origin", r.Header.Get("Origin"))
			return &failure{http.StatusForbidden, Error{Code: codeUnauthorized,
				Message: "This request came from another site, so dlish refused it. If you use a reverse proxy, let it pass the Host header on."}}
		}
		// A page elsewhere cannot send JSON without the browser asking dlish first, which it refuses.
		want := "application/json"
		if route.plainText {
			want = "text/plain"
		}
		if got, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(got), want) {
			return &failure{http.StatusUnsupportedMediaType, Error{Code: codeValidation,
				Message: "Send this request with Content-Type: " + want + "."}}
		}
	}
	if route.open {
		return nil
	}
	return s.requireSession(r)
}
