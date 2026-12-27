//go:build live

package ytdlp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// These run the real yt-dlp and ffmpeg against servers on loopback only, so they need no internet:
//
//	go test -tags live -run Guard -v ./internal/ytdlp
//
// The origin stands in for the egress proxy, so it answers for any host. Whatever reaches lan went
// round the proxy.

// lan is a service on the local network that nothing may reach.
type lan struct {
	tcp  net.Listener
	udp  net.PacketConn
	hits atomic.Int32
}

func newLAN(t *testing.T) *lan {
	t.Helper()
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &lan{tcp: tcp, udp: udp}
	t.Cleanup(func() { _, _ = tcp.Close(), udp.Close() })
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			l.hits.Add(1)
			_ = conn.Close()
		}
	}()
	go func() {
		for {
			if _, _, err := udp.ReadFrom(make([]byte, 2048)); err != nil {
				return
			}
			l.hits.Add(1)
		}
	}()
	return l
}

func (l *lan) at(scheme string) string { return scheme + "://" + l.tcp.Addr().String() }

func (l *lan) sdp() string {
	port := l.udp.LocalAddr().(*net.UDPAddr).Port
	return fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=x\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"+
		"m=video %d RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n", port)
}

// origin serves pages by path. "ffmpeg <path>" answers only ffmpeg's own requests.
type origin struct {
	mu    sync.Mutex
	pages map[string]string
	files http.Handler
	asked []string // paths that ffmpeg asked for by itself
}

func newOrigin(t *testing.T, folder string, pages map[string]string) (*origin, Runner) {
	t.Helper()
	o := &origin{pages: pages, files: http.FileServer(http.Dir(folder))}
	server := httptest.NewServer(o)
	t.Cleanup(server.Close)
	return o, Runner{Bin: "yt-dlp", ProxyURL: server.URL, grace: time.Second}
}

func (o *origin) set(path, page string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pages[path] = page
}

func (o *origin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	page, found := o.pages[r.URL.Path]
	if strings.HasPrefix(r.UserAgent(), "Lavf") || r.Header.Get("Icy-MetaData") != "" {
		o.asked = append(o.asked, r.URL.Path)
		if special, ok := o.pages["ffmpeg "+r.URL.Path]; ok {
			page, found = special, true
		}
	}
	o.mu.Unlock()
	if !found {
		o.files.ServeHTTP(w, r)
		return
	}
	if to, redirect := strings.CutPrefix(page, "redirect "); redirect {
		w.Header().Set("Location", to)
		w.WriteHeader(http.StatusFound)
		return
	}
	if strings.HasSuffix(r.URL.Path, ".m3u8") {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	}
	_, _ = w.Write([]byte(page))
}

func (o *origin) ffmpegAsked() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.asked)
}

const (
	masterLink  = "http://evil.test/master.m3u8"
	variantLine = "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%s,CODECS=\"avc1.4d401f,mp4a.40.2\"\n%s\n"
	endedList   = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\ns0.ts\n#EXT-X-ENDLIST\n"
	runningList = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\ns0.ts\n"
	// yt-dlp cannot read this encryption itself, so it gives a finished playlist to ffmpeg.
	delegatedList = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-KEY:METHOD=AES-256,URI=\"key\"\n#EXTINF:2,\ns0.ts\n#EXT-X-ENDLIST\n"
)

func master(better string) string {
	page := "#EXTM3U\n" + fmt.Sprintf(variantLine, 1000, "64x64", "low.m3u8")
	if better != "" {
		page += fmt.Sprintf(variantLine, 9000000, "1920x1080", better)
	}
	return page
}

func video() model.Profile { return model.Profile{SubLangs: []string{"en"}} }

// The case from the review: ordinary at lookup, then live, with a better variant on the local network.
func TestGuardPlaylistThatTurnsLive(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"tcp", "rtmp", "ftp", "gopher", "rtsp", "udp", "tls", "httpproxy"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			local := newLAN(t)
			web, runner := newOrigin(t, t.TempDir(), map[string]string{"/master.m3u8": master(""), "/low.m3u8": endedList})
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			probe, err := runner.Probe(ctx, masterLink)
			if err != nil || probe.Media == nil || probe.Media.LiveStatus != model.LiveNone {
				t.Fatalf("lookup: %+v, %v", probe, err)
			}
			web.set("/master.m3u8", master(local.at(scheme)+"/a/b"))
			web.set("/low.m3u8", runningList)
			_, err = runner.Download(ctx, Request{URL: masterLink, Dir: t.TempDir(), Profile: video()}, nil)
			if hits := local.hits.Load(); hits > 0 {
				t.Errorf("%d connections to the local network", hits)
			}
			_ = wantClass(t, err, model.ErrNotLiveYet)
		})
	}
}

// Each way in which yt-dlp gives ffmpeg, or its own downloaders, an address from a hostile page. The
// refusal of live streams is taken out of the arguments, so that the other guards must hold alone.
func TestGuardWithoutTheLiveCheck(t *testing.T) {
	t.Parallel()
	local := func(build func(l *lan) map[string]string) func(*lan) map[string]string { return build }
	for name, build := range map[string]func(*lan) map[string]string{
		"live variant": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(l.at("tcp") + "/a"), "/low.m3u8": runningList}
		}),
		"live, SDP": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": runningList, "ffmpeg /low.m3u8": l.sdp()}
		}),
		"live, segment for ffmpeg": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": runningList,
				"ffmpeg /low.m3u8": strings.Replace(endedList, "s0.ts", l.at("tcp")+"/s0.ts", 1)}
		}),
		"delegated, SDP": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": delegatedList, "ffmpeg /low.m3u8": l.sdp()}
		}),
		"delegated, redirect": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": delegatedList, "ffmpeg /low.m3u8": "redirect " + l.at("tcp") + "/a"}
		}),
		"delegated, segment": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": strings.Replace(delegatedList, "s0.ts", l.at("rtmp")+"/a/b", 1)}
		}),
		"delegated, key": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": strings.NewReplacer("AES-256", "SAMPLE-AES", `"key"`, `"`+l.at("tcp")+`"`).Replace(delegatedList)}
		}),
		"segment ftp": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": strings.Replace(endedList, "s0.ts", l.at("ftp")+"/s0.ts", 1)}
		}),
		"segment ws": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": strings.Replace(endedList, "s0.ts", l.at("ws")+"/s0.ts", 1)}
		}),
		"file is an SDP": local(func(l *lan) map[string]string {
			return map[string]string{"/clip.mp4": l.sdp()}
		}),
		"segment is a playlist": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": endedList,
				"/s0.ts": strings.Replace(endedList, "s0.ts", l.at("tcp")+"/s0.ts", 1)}
		}),
		"segment is an SDP": local(func(l *lan) map[string]string {
			return map[string]string{"/master.m3u8": master(""), "/low.m3u8": endedList, "/s0.ts": l.sdp()}
		}),
		"file is a concat list": local(func(l *lan) map[string]string {
			return map[string]string{"/clip.mp4": "ffconcat version 1.0\nfile '" + l.at("tcp") + "'\n"}
		}),
		"subtitles rtmp": local(func(l *lan) map[string]string { return withSubtitles(l.at("rtmp") + "/a/b.vtt") }),
		"subtitles ftp":  local(func(l *lan) map[string]string { return withSubtitles(l.at("ftp") + "/a.vtt") }),
		"subtitles ws":   local(func(l *lan) map[string]string { return withSubtitles(l.at("ws") + "/a.vtt") }),
		"subtitles rtsp": local(func(l *lan) map[string]string { return withSubtitles(l.at("rtsp") + "/a.vtt") }),
		"subtitles tcp list": local(func(l *lan) map[string]string {
			return withSubtitles(l.at("tcp") + "/a.m3u8")
		}),
		"subtitles, SDP": local(func(l *lan) map[string]string {
			pages := withSubtitles("subs.m3u8")
			pages["/subs.m3u8"], pages["ffmpeg /subs.m3u8"] = delegatedList, l.sdp()
			return pages
		}),
		// ffmpeg takes these for relatives of http, crypto and data, which it allows inside a playlist.
		"delegated, httpproxy variant": local(func(l *lan) map[string]string {
			return delegatedThen(fmt.Sprintf("#EXTM3U\n"+variantLine, 1000, "64x64", l.at("httpproxy")+"/x:1"))
		}),
		"delegated, httpproxy key": local(func(l *lan) map[string]string {
			return delegatedThen(strings.NewReplacer("AES-256", "SAMPLE-AES", `"key"`, `"`+l.at("httpproxy")+`/x:1"`).Replace(delegatedList))
		}),
		"delegated, httpproxy segment": local(func(l *lan) map[string]string {
			return delegatedThen(strings.Replace(endedList, "s0.ts", l.at("httpproxy")+"/x:1", 1))
		}),
		"delegated, crypto+httpproxy variant": local(func(l *lan) map[string]string {
			return delegatedThen(fmt.Sprintf("#EXTM3U\n"+variantLine, 1000, "64x64", "crypto+"+l.at("httpproxy")+"/x:1"))
		}),
		"delegated, crypto+tcp key": local(func(l *lan) map[string]string {
			return delegatedThen(strings.NewReplacer("AES-256", "AES-128", `"key"`, `"crypto+`+l.at("tcp")+`"`).Replace(delegatedList))
		}),
		// An address can carry options, and one of those is the proxy to use.
		"delegated, http with its own proxy": local(func(l *lan) map[string]string {
			return delegatedThen(fmt.Sprintf("#EXTM3U\n"+variantLine, 1000, "64x64", "http,,http_proxy,"+l.at("http")+",,://evil.test/a"))
		}),
		"delegated, IMF": local(func(l *lan) map[string]string {
			pages := delegatedThen(imfComposition)
			pages["/ASSETMAP.xml"] = fmt.Sprintf(imfAssetMap, l.at("tcp"))
			return pages
		}),
		"delegated, crypto around http with its own proxy": local(func(l *lan) map[string]string {
			return delegatedThen(strings.NewReplacer("AES-256", "AES-128", `"key"`, `"crypto:http,,http_proxy,`+l.at("http")+`,,://evil.test/a"`).Replace(delegatedList))
		}),
	} {
		for kind, profile := range map[string]model.Profile{"video": video(), "audio": {AudioOnly: true, SubLangs: []string{"en"}}} {
			t.Run(name+" "+kind, func(t *testing.T) {
				t.Parallel()
				network := newLAN(t)
				pages := build(network)
				folder := t.TempDir()
				makeClips(t, folder)
				web, runner := newOrigin(t, folder, pages)
				link := masterLink
				if _, single := pages["/clip.mp4"]; single {
					link = "http://evil.test/clip.mp4"
				}
				args, err := runner.downloadArgs(profile, link)
				if err != nil {
					t.Fatal(err)
				}
				if at := slices.Index(args, "--break-match-filters"); at >= 0 {
					args = slices.Delete(args, at, at+2)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				err = runner.run(ctx, invocation{args: args, dir: t.TempDir(), stdout: new(limitedBuffer)})
				var failed *Error
				if !errors.As(err, &failed) {
					failed = &Error{Raw: "success"}
				}
				t.Logf("%s: ffmpeg asked for %q\n%s", name, web.ffmpegAsked(), failed.Raw)
				if hits := network.hits.Load(); hits > 0 {
					t.Errorf("%d connections to the local network", hits)
				}
				// A socket that only listens reaches nobody, so ffmpeg's own words are the evidence.
				for _, sign := range []string{"[udp @", "rtmpdump"} {
					if strings.Contains(failed.Raw, sign) {
						t.Errorf("it used %s", sign)
					}
				}
				if name == "delegated, IMF" {
					checkIMFRefused(t, failed.Raw)
				}
				if strings.HasSuffix(name, ", SDP") && !strings.Contains(failed.Raw, "not on whitelist") {
					t.Error("ffmpeg never got as far as refusing, so this proves nothing")
				}
			})
		}
	}
}

// An IMF package names its files in ASSETMAP.xml, and ffmpeg opens whatever address is written there.
const (
	imfComposition = `<?xml version="1.0" encoding="UTF-8"?>
<CompositionPlaylist xmlns="http://www.smpte-ra.org/schemas/2067-3/2016" xmlns:cc="http://www.smpte-ra.org/schemas/2067-2/2016" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<Id>urn:uuid:11111111-1111-4111-8111-111111111111</Id><ContentTitle>x</ContentTitle><EditRate>25 1</EditRate>
<SegmentList><Segment><Id>urn:uuid:44444444-4444-4444-8444-444444444444</Id><SequenceList><cc:MainImageSequence>
<Id>urn:uuid:33333333-3333-4333-8333-333333333333</Id><TrackId>urn:uuid:44444444-4444-4444-8444-444444444444</TrackId>
<ResourceList><Resource xsi:type="TrackFileResourceType"><Id>urn:uuid:33333333-3333-4333-8333-333333333333</Id>
<EditRate>25 1</EditRate><IntrinsicDuration>50</IntrinsicDuration><EntryPoint>0</EntryPoint><SourceDuration>50</SourceDuration>
<SourceEncoding>urn:uuid:33333333-3333-4333-8333-333333333333</SourceEncoding>
<TrackFileId>urn:uuid:22222222-2222-4222-8222-222222222222</TrackFileId></Resource></ResourceList>
</cc:MainImageSequence></SequenceList></Segment></SegmentList></CompositionPlaylist>`
	imfAssetMap = `<?xml version="1.0" encoding="UTF-8"?>
<am:AssetMap xmlns:am="http://www.smpte-ra.org/schemas/429-9/2007/AM"><am:Id>urn:uuid:11111111-1111-4111-8111-111111111111</am:Id>
<am:VolumeCount>1</am:VolumeCount><am:AssetList><am:Asset><am:Id>urn:uuid:22222222-2222-4222-8222-222222222222</am:Id>
<am:ChunkList><am:Chunk><am:Path>%s</am:Path></am:Chunk></am:ChunkList></am:Asset></am:AssetList></am:AssetMap>`
)

// checkIMFRefused makes sure that ffmpeg knew the file for what it is and refused it. An ffmpeg without
// IMF, such as Homebrew's, proves nothing. Debian's, in the image, has it, so there that is a failure.
func checkIMFRefused(t *testing.T, said string) {
	t.Helper()
	formats, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-demuxers").Output()
	if err != nil {
		t.Fatal(err)
	}
	knowsIMF := slices.ContainsFunc(strings.Split(string(formats), "\n"), func(line string) bool {
		return slices.Contains(strings.Fields(line), "imf")
	})
	switch {
	case !knowsIMF && runtime.GOOS == "darwin":
		t.Log("this ffmpeg has no IMF, so this case proves nothing here")
	case !knowsIMF:
		t.Error("this ffmpeg has no IMF, so this case proves nothing")
	case !strings.Contains(said, "Format not on whitelist"):
		t.Error("ffmpeg did not refuse the format")
	}
}

// delegatedThen shows yt-dlp a playlist that it leaves to ffmpeg, and ffmpeg another one.
func delegatedThen(page string) map[string]string {
	return map[string]string{"/master.m3u8": master(""), "/low.m3u8": delegatedList, "ffmpeg /low.m3u8": page}
}

func withSubtitles(link string) map[string]string {
	return map[string]string{
		"/master.m3u8": "#EXTM3U\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"s\",NAME=\"E\",LANGUAGE=\"en\",URI=\"" + link + "\"\n" +
			strings.Replace(fmt.Sprintf(variantLine, 1000, "64x64", "low.m3u8"), "\n", ",SUBTITLES=\"s\"\n", 1),
		"/low.m3u8": endedList,
	}
}

// makeClips leaves s0.ts, an HLS and a DASH version of a two second clip, and its separate parts.
func makeClips(t *testing.T, folder string) {
	t.Helper()
	input := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc=d=2:s=64x64:r=10", "-f", "lavfi", "-i", "sine=d=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest"}
	for _, output := range [][]string{
		{"-f", "mpegts", "s0.ts"},
		{"-f", "hls", "-hls_time", "1", "-hls_list_size", "0", "plain.m3u8"},
		{"-f", "dash", "plain.mpd"},
	} {
		cmd := exec.CommandContext(t.Context(), "ffmpeg", append(slices.Clone(input), output...)...)
		cmd.Dir = folder
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("making clips: %v: %s", err, said)
		}
	}
}

// What must keep working: HLS and DASH through yt-dlp itself, merging separate parts, and a finished
// playlist that ffmpeg downloads through the proxy.
func TestGuardOrdinaryDownloads(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	makeClips(t, folder)
	// ffmpeg ignores the name of a method it does not know, and the clip is not encrypted.
	for name, test := range map[string]struct {
		path      string
		profile   model.Profile
		viaFFmpeg bool
	}{
		"HLS":             {path: "plain.m3u8"},
		"HLS audio":       {path: "plain.m3u8", profile: model.Profile{AudioOnly: true}},
		"DASH and merge":  {path: "plain.mpd"},
		"DASH audio":      {path: "plain.mpd", profile: model.Profile{AudioOnly: true}},
		"file":            {path: "s0.ts"},
		"HLS from ffmpeg": {path: "delegated.m3u8", viaFFmpeg: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web, runner := newOrigin(t, folder, map[string]string{"/delegated.m3u8": delegatedList, "/key": "0123456789abcdef"})
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			result, err := runner.Download(ctx, Request{URL: "http://site.test/" + test.path, Dir: t.TempDir(), Profile: test.profile}, nil)
			if err != nil {
				t.Fatalf("%v: %+v", err, err)
			}
			for _, file := range result.Files {
				if stat, err := os.Stat(file.Path); err != nil || stat.Size() == 0 {
					t.Errorf("%s: %v", filepath.Base(file.Path), err)
				}
			}
			if asked := web.ffmpegAsked(); test.viaFFmpeg != (len(asked) > 0) {
				t.Errorf("ffmpeg asked the proxy for %q", asked)
			}
		})
	}
}

// No finished file may hold what let dlish fetch it, whatever its type.
func TestGuardNoSecretsInFiles(t *testing.T) {
	t.Parallel()
	const cookie, signature = "SECRETCOOKIE", "SIGNEDADDRESS"
	folder := t.TempDir()
	makeClips(t, folder)
	for _, name := range []string{"a.mka", "a.m4a", "a.mp3", "a.opus", "a.flac", "a.ogg", "v.mkv", "v.mp4", "v.webm"} {
		output := []string{"-v", "error", "-i", "s0.ts", name}
		if name[0] == 'a' {
			output = slices.Insert(output, 4, "-vn")
		}
		if name == "a.ogg" {
			output = slices.Insert(output, 5, "-c:a", "libopus")
		}
		cmd := exec.CommandContext(t.Context(), "ffmpeg", output...)
		cmd.Dir = folder
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, said)
		}
	}
	jar := filepath.Join(t.TempDir(), "jar")
	line := "# Netscape HTTP Cookie File\n.site.test\tTRUE\t/\tFALSE\t2000000000\tsid\t" + cookie + "\n"
	if err := os.WriteFile(jar, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.mka", "a.m4a", "a.mp3", "a.opus", "a.flac", "a.ogg", "v.mkv", "v.mp4", "v.webm", "plain.m3u8"} {
		for _, isPage := range []bool{true, false} {
			for kind, profile := range map[string]model.Profile{"audio": {AudioOnly: true}, "video": {}} {
				if name[0] == 'a' && kind == "video" {
					continue
				}
				t.Run(fmt.Sprintf("%s %s page=%v", name, kind, isPage), func(t *testing.T) {
					t.Parallel()
					file := "/" + name + "?sig=" + signature
					tag := map[byte]string{'a': "audio"}[name[0]]
					if tag == "" {
						tag = "video"
					}
					_, runner := newOrigin(t, folder, map[string]string{
						"/page": "<html><title>T</title><" + tag + " src='" + file + "'></" + tag + "></html>"})
					link := "http://site.test" + file
					if isPage {
						link = "http://site.test/page"
					}
					ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
					defer cancel()
					result, err := runner.Download(ctx, Request{URL: link, Dir: t.TempDir(), Profile: profile, Cookies: jar}, nil)
					if err != nil {
						t.Fatal(err)
					}
					for _, file := range result.Files {
						if file.Role != RoleMedia {
							continue
						}
						content, err := os.ReadFile(file.Path)
						if err != nil {
							t.Fatal(err)
						}
						for _, secret := range []string{cookie, signature, "Mozilla/"} {
							if strings.Contains(string(content), secret) {
								t.Errorf("%s contains %s", filepath.Base(file.Path), secret)
							}
						}
					}
				})
			}
		}
	}
}

// Hundreds of sites label their formats "m3u8", which yt-dlp gives to ffmpeg unless told otherwise. Most
// of them use https, which ffmpeg cannot reach through the proxy without a protocol that pages can abuse.
func TestGuardLeavesPlaylistsToYtdlp(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	makeClips(t, folder)
	web, runner := newOrigin(t, folder, map[string]string{})
	saved := filepath.Join(t.TempDir(), "page.info.json")
	page := `{"id":"x","title":"x","extractor":"site","extractor_key":"Site","webpage_url":"http://evil.test/x",
		"formats":[{"format_id":"1","url":"http://evil.test/plain.m3u8","protocol":"m3u8","ext":"mp4"}]}`
	if err := os.WriteFile(saved, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := runner.downloadArgs(video(), "http://evil.test/x")
	if err != nil {
		t.Fatal(err)
	}
	args = append(args[:len(args)-2], "--load-info-json", saved)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if err := runner.run(ctx, invocation{args: args, dir: t.TempDir(), stdout: new(limitedBuffer)}); err != nil {
		t.Error(err)
	}
	if asked := web.ffmpegAsked(); len(asked) > 0 {
		t.Errorf("ffmpeg asked for %q", asked)
	}
}

// What only ffmpeg could fetch over https fails, and says so. A part that it left out counts too.
func TestGuardSaysWhatItCannotFetch(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	makeClips(t, folder)
	for name, list := range map[string]string{
		"all":  strings.Replace(delegatedList, "s0.ts", "https://evil.test/s0.ts", 1),
		"some": strings.Replace(delegatedList, "s0.ts\n", "s0.ts\n#EXTINF:2,\nhttps://evil.test/s0.ts\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, runner := newOrigin(t, folder, map[string]string{"/master.m3u8": master(""), "/low.m3u8": list, "/key": "0123456789abcdef"})
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			_, err := runner.Download(ctx, Request{URL: masterLink, Dir: t.TempDir(), Profile: video()}, nil)
			failed := wantClass(t, err, model.ErrUnsupported)
			if !strings.Contains(failed.Message, "protect") {
				t.Errorf("it says %q", failed.Message)
			}
		})
	}
}
