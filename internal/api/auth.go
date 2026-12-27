// The one account: first run, signing in and out, and the check every other route makes.
package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie   = "dlish_session"
	sessionLifetime = 30 * 24 * time.Hour

	minPassword = 8
	// maxCredential keeps the slow password hash from being fed megabytes.
	maxCredential = 256
)

func (s *Server) getHealth(http.ResponseWriter, *http.Request) (any, error) {
	return Health{Status: "ok", Version: s.Version}, nil
}

func (s *Server) getSession(_ http.ResponseWriter, r *http.Request) (any, error) {
	if s.SuppressAuth {
		return Session{SignedIn: true, Username: "development"}, nil
	}
	exists, err := s.Store.HasAccount(r.Context())
	if err != nil || !exists {
		return Session{SetupNeeded: !exists}, err
	}
	if s.requireSession(r) != nil {
		return Session{}, nil
	}
	return s.signedIn(r.Context())
}

func (s *Server) signedIn(ctx context.Context) (Session, error) {
	name, err := s.Store.Username(ctx)
	return Session{SignedIn: true, Username: name}, err
}

// PasswordProblem says what is wrong with a new password, for the person choosing it, or nothing.
func PasswordProblem(password string) string {
	if len([]rune(password)) < minPassword {
		return fmt.Sprintf("Use a password of at least %d characters.", minPassword)
	}
	if len(password) > maxCredential {
		return fmt.Sprintf("Use a password of at most %d bytes.", maxCredential)
	}
	return ""
}

// postSetup creates the account. The database accepts only one, so of two requests that race here,
// one wins and the other is told to sign in.
func (s *Server) postSetup(w http.ResponseWriter, r *http.Request) (any, error) {
	given, err := decode[Credentials](r)
	if err != nil {
		return nil, err
	}
	if exists, err := s.Store.HasAccount(r.Context()); err != nil {
		return nil, err
	} else if exists {
		return nil, conflict("An account already exists. Sign in instead.")
	}
	if !isLocalName(r.Host) {
		return nil, &failure{http.StatusForbidden, Error{Code: codeForbidden, Message: "For safety, the first account cannot be made through a public name. " +
			"Open dlish once by its address, such as http://192.168.1.10:8425, and make the account there. After that, this name works too."}}
	}
	name := strings.TrimSpace(given.Username)
	if name == "" || len(name) > maxCredential {
		return nil, invalid("Choose a name to sign in with.")
	}
	if problem := PasswordProblem(given.Password); problem != "" {
		return nil, invalid(problem)
	}
	if err := s.Store.CreateAccount(r.Context(), name, given.Password); err != nil {
		return nil, err
	}
	return s.startSession(w, r)
}

// localSuffixes are the endings that public DNS does not serve.
var localSuffixes = []string{".local", ".lan", ".internal", ".home.arpa"}

// isLocalName reports whether a Host header is an address or a name that only a local network knows.
// Until there is an account, a web page open in any browser at home could otherwise make it: the page
// points its own name at this machine (DNS rebinding) and then counts as the same origin.
func isLocalName(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return true
	}
	if host == "" || strings.HasPrefix(host, ".") {
		return false
	}
	isLocal := func(suffix string) bool { return strings.HasSuffix(host, suffix) }
	return !strings.Contains(host, ".") || slices.ContainsFunc(localSuffixes, isLocal)
}

func (s *Server) postSession(w http.ResponseWriter, r *http.Request) (any, error) {
	given, err := decode[Credentials](r)
	if err != nil {
		return nil, err
	}
	forget, crowded, allowed := s.logins.attempt(r.RemoteAddr, time.Now())
	if !allowed {
		return nil, &failure{http.StatusTooManyRequests, Error{Code: codeRateLimited,
			Message: "That was too many wrong passwords. Wait five minutes, then try again."}}
	}
	if crowded {
		if err := s.logins.wait(r.Context()); err != nil {
			forget() // the password was never looked at
			return nil, err
		}
	}
	if len(given.Username) > maxCredential || len(given.Password) > maxCredential {
		return nil, invalid("That name or password is too long.")
	}
	if err := s.Store.CheckLogin(r.Context(), strings.TrimSpace(given.Username), given.Password); err != nil {
		return nil, err
	}
	forget()
	return s.startSession(w, r)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) (any, error) {
	token, err := s.Store.CreateSession(r.Context(), sessionLifetime)
	if err != nil {
		return nil, err
	}
	http.SetCookie(w, cookieFor(r, token, int(sessionLifetime.Seconds())))
	return s.signedIn(r.Context())
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) (any, error) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := s.Store.DeleteSession(r.Context(), cookie.Value); err != nil {
			return nil, err
		}
	}
	http.SetCookie(w, cookieFor(r, "", -1))
	return nil, nil
}

func cookieFor(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		// A forged header could only make the cookie stricter.
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	}
}

func (s *Server) requireSession(r *http.Request) error {
	if s.SuppressAuth {
		return nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return &failure{http.StatusUnauthorized, Error{Code: codeUnauthorized, Message: "Sign in again."}}
	}
	return s.Store.CheckSession(r.Context(), cookie.Value)
}

// ---- Guessing passwords ----

const (
	// A person retries quickly after a typo, so a window of minutes beats a delay between tries.
	loginWindow = 5 * time.Minute
	loginTries  = 10
	// loginTriesOverall is when guessing from many addresses is slowed down. Refusing here would let a
	// few machines keep the owner out.
	loginTriesOverall = 100
	loginDelay        = 2 * time.Second
	// loginWaiting bounds how many are held back at once, and with loginDelay how fast all addresses
	// together can guess: 16 a second.
	loginWaiting = 32
)

// loginLimit counts recent wrong passwords by address.
type loginLimit struct {
	mu      sync.Mutex
	tries   map[netip.Prefix][]time.Time
	waiting chan struct{}
}

func newLoginLimit() *loginLimit {
	return &loginLimit{tries: map[netip.Prefix][]time.Time{}, waiting: make(chan struct{}, loginWaiting)}
}

// wait holds back one try while many are being made.
func (l *loginLimit) wait(ctx context.Context) error {
	select {
	case l.waiting <- struct{}{}:
	default:
		return &failure{http.StatusTooManyRequests, Error{Code: codeRateLimited,
			Message: "Too many people are trying to sign in right now. Try again in a few seconds."}}
	}
	defer func() { <-l.waiting }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(loginDelay):
		return nil
	}
}

// attempt counts a try before the password is checked, so that parallel guesses cannot slip through.
// Call forget if it was right. crowded means to wait first.
func (l *loginLimit) attempt(remote string, now time.Time) (forget func(), crowded, allowed bool) {
	key := addressKey(remote)
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for address, times := range l.tries {
		for len(times) > 0 && now.Sub(times[0]) >= loginWindow {
			times = times[1:]
		}
		if l.tries[address] = times; len(times) == 0 {
			delete(l.tries, address)
		}
		total += len(times)
	}
	if len(l.tries[key]) >= loginTries {
		return nil, false, false
	}
	l.tries[key] = append(l.tries[key], now)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.tries, key)
	}, total >= loginTriesOverall, true
}

// addressKey groups IPv6 by network, as one home has billions of addresses. Forwarding headers are
// not used, because anyone can write them.
func addressKey(remote string) netip.Prefix {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Prefix{}
	}
	bits := 64
	if address = address.Unmap().WithZone(""); address.Is4() {
		bits = 32
	}
	return netip.PrefixFrom(address, bits).Masked()
}
