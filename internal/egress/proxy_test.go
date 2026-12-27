package egress

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}

func startProxy(t testing.TB, allow []netip.Prefix, silence time.Duration) *Proxy {
	t.Helper()
	proxy, err := start(allow, silence)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy
}

// clientThrough makes an HTTP client that uses the proxy URL and trusts any test certificate.
func clientThrough(t testing.TB, proxyURL string) *http.Client {
	t.Helper()
	parsed, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:              http.ProxyURL(parsed),
		TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
		DisableCompression: true,
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func TestForwardsPlainAndTunnelledRequests(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("the proxy leaked its own headers to the server")
		}
		_, _ = io.WriteString(w, r.Method+" "+r.RequestURI+" "+r.Header.Get("Range"))
	})
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	client := clientThrough(t, startProxy(t, loopback, time.Minute).URL())

	for _, server := range []*httptest.Server{plain, secure} {
		// The semicolon is what ReverseProxy would drop from a signed URL.
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/v?sig=a;b&x=%zz", nil)
		req.Header.Set("Range", "bytes=5-")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if want := "GET /v?sig=a;b&x=%zz bytes=5-"; string(body) != want {
			t.Errorf("%s: server saw %q, want %q", server.URL, body, want)
		}
	}
}

func TestRequiresCredential(t *testing.T) {
	proxy := startProxy(t, loopback, time.Minute)
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("an unauthorised request reached the server")
	}))
	defer target.Close()
	for _, user := range []string{"", "dlish:wrong@", "dlish@", "other:" + proxy.secret + "@"} {
		res, err := clientThrough(t, "http://"+user+proxy.address).Get(target.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("credential %q: status %d, want 407", user, res.StatusCode)
		}
	}
	// ffmpeg first asks without a credential and answers this challenge.
	reply := rawRequest(t, proxy, "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n")
	if !strings.HasPrefix(reply, "HTTP/1.1 407") || !strings.Contains(reply, "Proxy-Authenticate: Basic") {
		t.Errorf("CONNECT without a credential: %q", reply)
	}
}

func rawRequest(t *testing.T, proxy *Proxy, request string) string {
	t.Helper()
	conn, err := net.Dial("tcp", proxy.address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out bytes.Buffer
	_, _ = fmt.Fprintf(&out, "HTTP/1.1 %s\r\n", res.Status)
	_ = res.Header.Write(&out)
	return out.String()
}

// "localhost" shows that a name is judged by the address it resolves to.
func TestRefusesPrivateAddressesByNameAndNumber(t *testing.T) {
	hit := func(http.ResponseWriter, *http.Request) { t.Error("a refused request reached the server") }
	target := httptest.NewServer(http.HandlerFunc(hit))
	defer target.Close()
	port := target.URL[strings.LastIndex(target.URL, ":"):]
	client := clientThrough(t, startProxy(t, nil, time.Minute).URL())

	for _, host := range []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]", "[::1]"} {
		res, err := client.Get("http://" + host + port)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != StatusRefused || !strings.Contains(res.Status, "Blocked by dlish") {
			t.Errorf("http %s: status %q", host, res.Status)
		}
		_, err = client.Get("https://" + host + port)
		if err == nil || !strings.Contains(err.Error(), "Blocked by dlish") {
			t.Errorf("https %s: error %v", host, err)
		}
	}
}

func TestAllowListCanChangeWhileRunning(t *testing.T) {
	proxy, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	proxyURL, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}}
	for _, step := range []struct {
		allow []netip.Prefix
		want  int
	}{{nil, StatusRefused}, {loopback, http.StatusOK}, {nil, StatusRefused}} {
		proxy.SetAllow(step.allow)
		response, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != step.want {
			t.Errorf("with %v allowed: status %d, want %d", step.allow, response.StatusCode, step.want)
		}
	}
}

func TestRefusesRedirectToPrivateAddress(t *testing.T) {
	// Only 127.0.0.1 is allowed, so ::1 stands in for the private target of a public page.
	public := httptest.NewServer(http.RedirectHandler("http://[::1]:9/secret", http.StatusFound))
	defer public.Close()
	proxy := startProxy(t, loopback[:1], time.Minute)
	res, err := clientThrough(t, proxy.URL()).Get(public.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != StatusRefused {
		t.Errorf("status %d, want %d", res.StatusCode, StatusRefused)
	}
}

func TestUnreachableServerIsNotReportedAsBlocked(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	res, err := clientThrough(t, startProxy(t, loopback, time.Minute).URL()).Get("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d, want 502", res.StatusCode)
	}
}

func TestRejectsOversizedHeaders(t *testing.T) {
	proxy := startProxy(t, loopback, time.Minute)
	request := "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\nX-Big: " +
		strings.Repeat("a", 2*maxHeaderBytes) + "\r\n\r\n"
	if reply := rawRequest(t, proxy, request); !strings.HasPrefix(reply, "HTTP/1.1 431") {
		t.Errorf("reply %.60q, want 431", reply)
	}
}

// A download may take any time in total as long as bytes keep coming; a silent one is dropped.
func TestSilenceLimitSparesSlowDownloads(t *testing.T) {
	const silence = 300 * time.Millisecond
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 10 {
			_, _ = io.WriteString(w, "x")
			_ = http.NewResponseController(w).Flush()
			time.Sleep(silence / 5)
		}
		if r.URL.Path == "/stall" {
			<-release
		}
	})
	for name, server := range map[string]*httptest.Server{
		"plain": httptest.NewServer(handler), "tunnel": httptest.NewTLSServer(handler),
	} {
		client := clientThrough(t, startProxy(t, loopback, silence).URL())
		body, err := fetch(client, server.URL+"/slow")
		if err != nil || len(body) != 10 {
			t.Errorf("%s: slow download gave %d bytes, %v", name, len(body), err)
		}
		if _, err := fetch(client, server.URL+"/stall"); err == nil {
			t.Errorf("%s: a stalled download was not dropped", name)
		}
		t.Cleanup(server.Close)
	}
	close(release)
}

func fetch(client *http.Client, address string) ([]byte, error) {
	res, err := client.Get(address)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(res.Body)
	return body, errors.Join(err, res.Body.Close())
}

func TestCloseDropsOpenTunnels(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = http.NewResponseController(w).Flush()
		close(started)
		<-release
	}))
	defer server.Close()
	defer close(release)
	proxy := startProxy(t, loopback, time.Minute)
	finished := make(chan error, 1)
	go func() {
		_, err := fetch(clientThrough(t, proxy.URL()), server.URL)
		finished <- err
	}()
	<-started
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err == nil {
			t.Error("the download succeeded after Close")
		}
	case <-time.After(5 * time.Second):
		t.Error("the tunnel outlived the proxy")
	}
}

// BenchmarkThroughput answers whether the proxy could slow a 4K download. "direct" is the ceiling
// of this machine's loopback without it.
func BenchmarkThroughput(b *testing.B) {
	const size = 256 << 20
	chunk := make([]byte, 1<<20)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range size / len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	plain, secure := httptest.NewServer(handler), httptest.NewTLSServer(handler)
	defer plain.Close()
	defer secure.Close()
	proxied := clientThrough(b, startProxy(b, loopback, time.Minute).URL())
	direct := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	for _, run := range []struct {
		name   string
		client *http.Client
		url    string
	}{
		{"http/direct", direct, plain.URL}, {"http/proxy", proxied, plain.URL},
		{"https/direct", direct, secure.URL}, {"https/proxy", proxied, secure.URL},
	} {
		b.Run(run.name, func(b *testing.B) {
			b.SetBytes(size)
			for b.Loop() {
				res, err := run.client.Get(run.url)
				if err != nil {
					b.Fatal(err)
				}
				if n, err := io.Copy(io.Discard, res.Body); err != nil || n != size {
					b.Fatalf("read %d bytes: %v", n, err)
				}
				_ = res.Body.Close()
			}
		})
	}
}

// 1.1.1.1 stands for a neighbour with a public address. The refusal comes before any connection.
func TestRefusesNeighboursWithPublicAddresses(t *testing.T) {
	proxy := startProxy(t, nil, time.Minute)
	proxy.interfaces = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.IPv4(1, 1, 1, 9), Mask: net.CIDRMask(24, 32)}}, nil
	}
	res, err := clientThrough(t, proxy.URL()).Get("http://1.1.1.1:9/")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != StatusRefused || !strings.Contains(res.Status, "same network") {
		t.Errorf("answered %s", res.Status)
	}
}
