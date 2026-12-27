// Package egress is the only way out to the network for yt-dlp and ffmpeg. It is an HTTP and
// CONNECT proxy on loopback that refuses private addresses, so a hostile page, redirect, manifest
// or DNS record cannot make dlish fetch something from the local network.
//
// It contains requests, not a compromised process: code running as yt-dlp could open its own socket.
package egress

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// StatusRefused is the response to a request the address policy stopped. curl and ffmpeg report
// only the number of a failed CONNECT, so it is one no real server sends; internal/ytdlp turns it
// into model.ErrBlocked.
const StatusRefused = 470

const (
	proxyUser      = "dlish"
	maxHeaderBytes = 64 << 10
	headerTimeout  = 10 * time.Second
	dialTimeout    = 20 * time.Second
	responseWait   = 60 * time.Second
	// silenceLimit ends a connection on which no byte has moved. ffmpeg has no timeout of its own
	// and would otherwise wait forever on a dead server. A slow download is never silent this long.
	silenceLimit = 5 * time.Minute
	// copyBuffer is larger than io.Copy's 32 KiB because 4K downloads are the point of the proxy.
	copyBuffer = 128 << 10
)

// Proxy is a running proxy. Create one with Start.
type Proxy struct {
	allow atomic.Pointer[[]netip.Prefix]
	// interfaces lists the machine's addresses. Asked for each connection, because providers change
	// IPv6 networks and Docker adds interfaces at any time.
	interfaces func() ([]net.Addr, error)
	address    string
	secret     string
	server     *http.Server
	forward    *httputil.ReverseProxy
	transport  *http.Transport
	dialer     net.Dialer
	silence    time.Duration
	// done ends open tunnels on Close: http.Server forgets a connection once it is hijacked.
	done context.Context
	stop context.CancelFunc
}

// Start listens on a random loopback port. Addresses in allow are reachable even when private; see
// ParseAllow. The caller must Close the proxy.
func Start(allow []netip.Prefix) (*Proxy, error) {
	return start(allow, silenceLimit)
}

func start(allow []netip.Prefix, silence time.Duration) (*Proxy, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting the outbound proxy: %w", err)
	}
	if _, err := net.InterfaceAddrs(); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("reading this machine's networks, which must be known to protect them: %w", err)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails: crypto/rand aborts the program instead

	proxy := &Proxy{
		interfaces: net.InterfaceAddrs,
		address:    listener.Addr().String(),
		secret:     hex.EncodeToString(secret),
		silence:    silence,
	}
	proxy.allow.Store(&allow)
	proxy.done, proxy.stop = context.WithCancel(context.Background())
	// ControlContext runs after name resolution, for each address, just before connecting to it. The
	// address checked is the one dialled, so a DNS answer that changes in between cannot get past.
	proxy.dialer = net.Dialer{Timeout: dialTimeout, ControlContext: proxy.checkBeforeConnect}
	proxy.transport = &http.Transport{
		DialContext:            proxy.dial,
		DisableCompression:     true, // pass bodies through as they are
		ResponseHeaderTimeout:  responseWait,
		MaxResponseHeaderBytes: 4 * maxHeaderBytes, // some sites set very many cookies
		IdleConnTimeout:        90 * time.Second,
	}
	quiet := log.New(io.Discard, "", 0) // the default log would print URLs, which may hold tokens
	proxy.forward = &httputil.ReverseProxy{
		Transport:     proxy.transport,
		Rewrite:       passThrough,
		FlushInterval: -1, // live streams arrive in small pieces
		ErrorHandler:  func(w http.ResponseWriter, _ *http.Request, err error) { writeFailure(w, err) },
		ErrorLog:      quiet,
	}
	// No ReadTimeout or WriteTimeout: they would cut off a long download.
	proxy.server = &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: headerTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          quiet,
	}
	go func() { _ = proxy.server.Serve(listener) }()
	return proxy, nil
}

// URL is the proxy's address with its credential. Treat it as a secret.
func (p *Proxy) URL() string {
	proxyURL := url.URL{Scheme: "http", User: url.UserPassword(proxyUser, p.secret), Host: p.address}
	return proxyURL.String()
}

// SetAllow replaces the private ranges that may be reached. It applies to connections made from now
// on; those in use continue, and idle ones are dropped so that they cannot be used again.
func (p *Proxy) SetAllow(allow []netip.Prefix) {
	p.allow.Store(&allow)
	p.transport.CloseIdleConnections()
}

// Close stops the proxy and drops every open connection.
func (p *Proxy) Close() error {
	p.stop()
	err := p.server.Close()
	p.transport.CloseIdleConnections()
	return err
}

// ---- Requests ----

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorised(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="dlish"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "this is a proxy for http and https", http.StatusBadRequest)
		return
	}
	p.forward.ServeHTTP(w, r)
}

// authorised compares digests so that timing reveals neither the credential nor its length.
func (p *Proxy) authorised(r *http.Request) bool {
	scheme, encoded, _ := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
	if !strings.EqualFold(scheme, "Basic") {
		return false
	}
	given, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	want := sha256.Sum256([]byte(proxyUser + ":" + p.secret))
	got := sha256.Sum256(given)
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

// passThrough undoes ReverseProxy's clean-up of the query string, which would break signed URLs.
func passThrough(r *httputil.ProxyRequest) {
	r.Out.URL.RawQuery = r.In.URL.RawQuery
}

// tunnel serves CONNECT, which carries every https request.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		writeFailure(w, err)
		return
	}
	defer func() { _ = upstream.Close() }()

	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "cannot open a tunnel", http.StatusInternalServerError)
		return
	}
	defer func() { _ = client.Close() }()
	// The server's header deadline would otherwise still apply to the tunnel.
	if err := client.SetDeadline(time.Time{}); err != nil {
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	defer context.AfterFunc(p.done, func() {
		_ = client.Close()
		_ = upstream.Close()
	})()
	relay(client, buffered.Reader, upstream)
}

// relay copies both ways until the server finishes. A client that stops sending may still be
// receiving, so its end only closes the sending half.
func relay(client net.Conn, fromClient *bufio.Reader, upstream net.Conn) {
	go func() {
		_, _ = io.CopyBuffer(upstream, onlyReader{fromClient}, make([]byte, copyBuffer))
		if half, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	_, _ = io.CopyBuffer(onlyWriter{client}, onlyReader{upstream}, make([]byte, copyBuffer))
}

// onlyReader and onlyWriter hide ReadFrom and WriteTo, which would ignore our buffer.
type onlyReader struct{ io.Reader }
type onlyWriter struct{ io.Writer }

// writeFailure answers for a connection that was refused or did not work. The reason goes in the
// status line because that is the part yt-dlp repeats in its error message.
func writeFailure(w http.ResponseWriter, err error) {
	status, reason := http.StatusBadGateway, "Could not reach the server"
	if refused, ok := asRefusal(err); ok {
		status, reason = StatusRefused, "Blocked by dlish: "+refused.Error()
	} else if isTimeout(err) {
		status, reason = http.StatusGatewayTimeout, "The server did not answer in time"
	}
	conn, _, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		http.Error(w, reason, status)
		return
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(headerTimeout))
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status, reason)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// ---- Dialling ----

// dial connects to host:port, which must resolve to an address the policy accepts.
func (p *Proxy) dial(ctx context.Context, _, hostPort string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return nil, fmt.Errorf("reading address %q: %w", hostPort, err)
	}
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
		return nil, fmt.Errorf("reading address %q: bad port", hostPort)
	}
	conn, err := p.dialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return nil, err
	}
	return &watchedConn{Conn: conn, limit: p.silence}, nil
}

func (p *Proxy) checkBeforeConnect(_ context.Context, _, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("reading resolved address %q: %w", address, err)
	}
	interfaces, err := p.interfaces()
	if err != nil {
		return fmt.Errorf("reading this machine's networks: %w", err)
	}
	return check(target.Addr(), *p.allow.Load(), ownNetworks(interfaces))
}

// watchedConn drops a connection after limit without a byte in either direction. It embeds the
// interface, not *net.TCPConn, whose ReadFrom would move bytes without extending the deadline.
type watchedConn struct {
	net.Conn
	limit time.Duration
}

// CloseWrite tells the server that nothing more will be sent.
func (c *watchedConn) CloseWrite() error {
	if tcp, ok := c.Conn.(*net.TCPConn); ok {
		return tcp.CloseWrite()
	}
	return nil
}

func (c *watchedConn) Read(b []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *watchedConn) Write(b []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}
