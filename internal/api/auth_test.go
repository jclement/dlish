package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var placeholders = regexp.MustCompile(`\{\w+\}`)

// request makes one for a route, with something in place of each {name}.
func request(route route) *http.Request {
	r := httptest.NewRequest(route.method, prefix+placeholders.ReplaceAllString(route.path, "1"), http.NoBody)
	if route.method != "GET" {
		r.Header.Set("Content-Type", "application/json")
		if route.plainText {
			r.Header.Set("Content-Type", "text/plain")
		}
	}
	return r
}

// Every route is checked by walking the table that serves them, so a new one cannot be forgotten.
func TestEveryRouteNeedsASession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.signedIn()
	handler := w.server.Handler()
	open := []string{}
	for _, route := range w.server.routes() {
		name := route.method + " " + route.path
		if route.open {
			open = append(open, name)
			continue
		}
		for _, cookie := range []string{"", "wrong", strings.Repeat("A", 43)} {
			r, answer := request(route), httptest.NewRecorder()
			if cookie != "" {
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
			}
			handler.ServeHTTP(answer, r)
			if answer.Code != http.StatusUnauthorized || !strings.Contains(answer.Body.String(), codeUnauthorized) {
				t.Errorf("%s with cookie %q answered %d: %s", name, cookie, answer.Code, answer.Body)
			}
		}
	}
	if want := []string{"GET /health", "GET /session", "POST /setup", "POST /session"}; !slices.Equal(open, want) {
		t.Errorf("open routes: %q, want %q", open, want)
	}
}

func TestEveryChangeIsRefusedFromAnotherSite(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	handler := w.server.Handler()
	send := func(route route, header, value string) int {
		r, answer := request(route), httptest.NewRecorder()
		r.Header.Set(header, value)
		handler.ServeHTTP(answer, r)
		return answer.Code
	}
	for _, route := range w.server.routes() {
		if route.method == "GET" {
			continue
		}
		name := route.method + " " + route.path
		if got := send(route, "Sec-Fetch-Site", "cross-site"); got != http.StatusForbidden {
			t.Errorf("%s from another site: %d", name, got)
		}
		if got := send(route, "Origin", "https://evil.test"); got != http.StatusForbidden {
			t.Errorf("%s with another origin: %d", name, got)
		}
		if got := send(route, "Content-Type", "application/x-www-form-urlencoded"); got != http.StatusUnsupportedMediaType {
			t.Errorf("%s from a form: %d", name, got)
		}
	}
}

func TestSetupCannotBeWonTwice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var session Session
	w.browser().want(http.StatusOK, "GET", "/session", nil, &session)
	if !session.SetupNeeded || session.SignedIn {
		t.Errorf("before setup: %+v", session)
	}
	w.browser().want(http.StatusBadRequest, "POST", "/setup", Credentials{"sam", "short"}, nil)
	var won, lost atomic.Int32
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			response := w.browser().send("POST", "/setup", Credentials{"sam", testPassword})
			_ = response.Body.Close()
			switch response.StatusCode {
			case http.StatusOK:
				won.Add(1)
			case http.StatusConflict:
				lost.Add(1)
			}
		})
	}
	all.Wait()
	if won.Load() != 1 || lost.Load() != 7 {
		t.Errorf("%d won and %d lost", won.Load(), lost.Load())
	}
}

func TestSignInAndOut(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.signedIn()
	b := w.browser()
	b.want(http.StatusUnauthorized, "GET", "/status", nil, nil)
	b.want(http.StatusUnauthorized, "POST", "/session", Credentials{"sam", "wrong password"}, nil)
	response := b.send("POST", "/session", Credentials{"sam", testPassword})
	_ = response.Body.Close()
	cookie := response.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure {
		t.Errorf("cookie: %+v", cookie)
	}
	var session Session
	b.want(http.StatusOK, "GET", "/session", nil, &session)
	if !session.SignedIn || session.Username != "sam" {
		t.Errorf("signed in: %+v", session)
	}
	b.want(http.StatusOK, "DELETE", "/session", nil, nil)
	b.want(http.StatusUnauthorized, "GET", "/status", nil, nil)

	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if !cookieFor(r, "x", 1).Secure {
		t.Error("the cookie is not Secure behind HTTPS")
	}
}

func TestLoginLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.signedIn()
	b := w.browser()
	for range loginTries {
		b.want(http.StatusUnauthorized, "POST", "/session", Credentials{"sam", "wrong password"}, nil)
	}
	b.want(http.StatusTooManyRequests, "POST", "/session", Credentials{"sam", testPassword}, nil)

	limit, now := newLoginLimit(), time.Now()
	for i := range loginTries {
		if _, allowed := limit.attempt("[2001:db8::1]:1", now); !allowed {
			t.Errorf("try %d was refused", i)
		}
	}
	if _, allowed := limit.attempt("[2001:db8::ffff]:2", now); allowed {
		t.Error("another address of the same network got more tries")
	}
	if _, allowed := limit.attempt("192.0.2.1:1", now); !allowed {
		t.Error("another network was refused")
	} else {
		limit.forget("192.0.2.1:1")
	}
	if _, allowed := limit.attempt("[2001:db8::1]:1", now.Add(loginWindow)); !allowed || len(limit.tries) != 1 {
		t.Errorf("after a while: allowed %v, %d addresses kept", allowed, len(limit.tries))
	}
}

func TestSuppressAuthAnswersOnlyLocally(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(cfg *Config) { cfg.SuppressAuth = true })
	w.browser().want(http.StatusOK, "GET", "/status", nil, nil)
	for host, want := range map[string]int{"localhost:8425": 200, "127.0.0.1": 200, "[::1]:8425": 200, "evil.test": 403, "evil.test:8425": 403} {
		r, answer := httptest.NewRequest("GET", prefix+"/status", nil), httptest.NewRecorder()
		r.Host = host
		w.server.Handler().ServeHTTP(answer, r)
		if answer.Code != want {
			t.Errorf("at %s: %d", host, answer.Code)
		}
	}
}

// Wrong passwords from many networks must not keep the owner out.
func TestManyGuessersDoNotLockTheOwnerOut(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.signedIn()
	for i := range 200 {
		w.server.logins.attempt(fmt.Sprintf("[2001:db8:%x::1]:1", i), time.Now())
	}
	w.browser().want(http.StatusOK, "POST", "/session", Credentials{"sam", testPassword}, nil)
}

// A web page can point its own name at this machine and so appear to be dlish's own origin. It cannot
// do that with an address or a name that public DNS does not serve.
func TestFirstAccountNeedsALocalName(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	setup := func(host string) *httptest.ResponseRecorder {
		body := strings.NewReader(`{"username": "sam", "password": "` + testPassword + `"}`)
		r, answer := httptest.NewRequest("POST", prefix+"/setup", body), httptest.NewRecorder()
		r.Host = host
		r.Header.Set("Content-Type", "application/json")
		w.server.Handler().ServeHTTP(answer, r)
		return answer
	}
	for _, host := range []string{"evil.test", "evil.test:8425", "dlish.example.com", "192.168.1.5.evil.test",
		"evil.local.test", "notlocalhost.test", "lan.evil.test", "", ".", ".local", "evil.test."} {
		answer := setup(host)
		if answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), "by its address") {
			t.Fatalf("%q answered %d: %s", host, answer.Code, answer.Body)
		}
	}
	for _, host := range []string{"192.168.1.5:8425", "192.168.1.5", "[fd00::5]:8425", "[::1]", "localhost:8425", "LOCALHOST", "nas:8425",
		"nas.local", "nas.LAN:80", "dlish.internal", "nas.home.arpa.", "nas.local."} {
		if !isLocalName(host) {
			t.Errorf("%q was refused", host)
		}
	}
	if answer := setup("nas.local:8425"); answer.Code != http.StatusOK {
		t.Errorf("nas.local answered %d: %s", answer.Code, answer.Body)
	}
	if answer := setup("evil.test"); answer.Code != http.StatusConflict {
		t.Errorf("with an account, evil.test answered %d", answer.Code)
	}
}

// While many addresses fail, tries wait. One that is dropped or turned away there was never looked at,
// so it must not wipe out the earlier ones, and one address must leave room for others.
func TestWaitingTriesDoNotResetTheLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.signedIn()
	fill := func(remote string, tries int) {
		for range tries {
			w.server.logins.attempt(remote, time.Now())
		}
	}
	for i := range 10 {
		fill(fmt.Sprintf("198.51.100.%d:1", i), 10)
	}
	send := func(ctx context.Context, remote, password string) int {
		body := strings.NewReader(`{"username": "sam", "password": "` + password + `"}`)
		r, answer := httptest.NewRequestWithContext(ctx, "POST", prefix+"/session", body), httptest.NewRecorder()
		r.RemoteAddr = remote
		r.Header.Set("Content-Type", "application/json")
		w.server.Handler().ServeHTTP(answer, r)
		return answer.Code
	}
	kept := func(remote string) int {
		w.server.logins.mu.Lock()
		defer w.server.logins.mu.Unlock()
		return len(w.server.logins.tries[addressKey(remote)])
	}

	const dropper, crowd, owner = "192.0.2.1:1", "192.0.2.2:1", "192.0.2.3:1"
	fill(dropper, 8)
	dropped, cancel := context.WithCancel(t.Context())
	cancel()
	send(dropped, dropper, "wrong password")
	if got := kept(dropper); got != 9 {
		t.Errorf("%d tries are left after a dropped one, want 9", got)
	}

	var waiting sync.WaitGroup
	codes := make(chan int, 8)
	for range cap(codes) {
		waiting.Go(func() { codes <- send(t.Context(), crowd, "wrong password") })
	}
	waiting.Wait()
	close(codes)
	turnedAway := 0
	for code := range codes {
		if code == http.StatusTooManyRequests {
			turnedAway++
		}
	}
	if turnedAway != 6 || kept(crowd) != 2 {
		t.Errorf("of 8 tries at once %d were turned away and %d counted", turnedAway, kept(crowd))
	}

	fill(owner, 5)
	for i := range 32 {
		waiting.Go(func() { send(t.Context(), fmt.Sprintf("203.0.113.%d:1", i/2), "wrong password") })
	}
	time.Sleep(300 * time.Millisecond) // all of them wait two seconds
	if code := send(t.Context(), owner, testPassword); code != http.StatusTooManyRequests || kept(owner) != 5 {
		t.Errorf("with every place taken: %d, %d tries kept, want 429 and 5", code, kept(owner))
	}
	waiting.Wait()
	if code := send(t.Context(), owner, testPassword); code != http.StatusOK || kept(owner) != 0 {
		t.Errorf("the right password: %d, %d tries kept", code, kept(owner))
	}
}

// Whoever has one IPv6 /48 has 65,536 networks of the size that counts as one address.
func TestOneSiteLeavesWaitingPlaces(t *testing.T) {
	t.Parallel()
	limit := newLoginLimit()
	taken := 0
	for i := range 40 {
		if limit.takePlace(addressKey(fmt.Sprintf("[2001:db8:1:%x::1]:1", i))) {
			taken++
		}
	}
	if taken != 4 {
		t.Errorf("one /48 took %d places, want 4", taken)
	}
	for _, other := range []string{"[2001:db8:2::1]:1", "192.0.2.1:1", "192.0.2.2:1", "192.0.2.3:1", "192.0.2.4:1", "192.0.2.5:1"} {
		if !limit.takePlace(addressKey(other)) {
			t.Errorf("no place for %s", other)
		}
	}
	limit.leavePlace(addressKey("[2001:db8:1::1]:1"))
	if !limit.takePlace(addressKey("[2001:db8:1:99::1]:1")) {
		t.Error("a place that was left is not free")
	}
}
