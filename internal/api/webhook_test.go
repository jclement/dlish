package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/jclement/dlish/internal/store"
)

func TestWebhookSettings(t *testing.T) {
	w := newWorld(t)
	b := w.signedIn()
	var answer json.RawMessage
	b.want(200, "GET", "/notifications", nil, &answer)
	if !strings.Contains(string(answer), `"problems":true`) || !strings.Contains(string(answer), `"videos":false`) {
		t.Fatal(string(answer))
	}
	received := make(chan string, 8)
	target := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		received <- r.Method + " " + string(data)
		if r.URL.Path == "/token" {
			out.Header().Set("Location", "/other")
			out.WriteHeader(302)
			_, _ = io.WriteString(out, "private reply")
		}
	}))
	defer target.Close()
	for _, address := range []string{"file:///tmp/test", "ftp://example.test", "https://", "bad"} {
		b.want(400, "PUT", "/notifications", map[string]any{"address": address, "format": "json"}, nil)
	}
	for _, format := range []string{"json", "discord", "slack", "ntfy"} {
		b.want(200, "PUT", "/notifications", map[string]any{"address": target.URL + "/token", "format": format, "problems": true, "origin": "https://example.test"}, &answer)
		if strings.Contains(string(answer), "token") || strings.Contains(string(answer), target.URL) {
			t.Fatal(string(answer))
		}
		b.want(200, "POST", "/notifications/test", nil, &answer)
		if !strings.Contains(string(answer), "302") || strings.Contains(string(answer), "private") || strings.Contains(string(answer), "token") {
			t.Fatal(string(answer))
		}
		got := <-received
		want := map[string]string{"discord": `"content":`, "slack": `"text":`, "json": `"event":"test"`, "ntfy": "POST This is a test from dlish."}
		if !strings.Contains(got, want[format]) {
			t.Fatal(format, got)
		}
		if !strings.HasPrefix(got, "POST ") || !strings.Contains(got, "dlish") || len(received) != 0 {
			t.Fatal(got)
		}
		if format == "json" && (!strings.Contains(got, `"event":"test"`) || !strings.Contains(got, "https://example.test") || !strings.Contains(got, `"time"`)) {
			t.Fatal(got)
		}
	}
	b.want(200, "PUT", "/notifications", map[string]any{"format": "json", "videos": true}, &answer)
	b.want(200, "GET", "/notifications", nil, &answer)
	if strings.Contains(string(answer), "token") || strings.Contains(string(answer), target.URL) || !strings.Contains(string(answer), `"saved":true`) {
		t.Fatal(string(answer))
	}
	b.want(200, "PUT", "/notifications", map[string]any{"address": target.URL, "format": "json"}, nil)
	b.want(200, "POST", "/notifications/test", nil, &answer)
	if !strings.Contains(string(answer), "accepted") || !strings.Contains(string(answer), "200") {
		t.Fatal(string(answer))
	}
	yaml, err := exportSetup(t.Context(), w.store)
	w.must(err)
	if strings.Contains(yaml, "/token") {
		t.Fatal("exported the address")
	}
	b.want(200, "DELETE", "/notifications", nil, &answer)
	b.want(400, "POST", "/notifications/test", nil, nil)
}

func TestWebhookDelivery(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	sent := make(chan notification, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		var msg notification
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		sent <- msg
		if msg.Event != "test" {
			out.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer receiver.Close()
	b := w.signedIn()
	b.want(200, "PUT", "/notifications", map[string]any{"address": receiver.URL, "format": "json", "problems": true}, nil)
	w.must(w.store.SetSetting(ctx, "ytdlp_problem", "failed"))
	now := time.Now().Add(time.Hour)
	for range 4 {
		w.server.sendNext(ctx, now)
		now = now.Add(time.Hour)
	}
	if len(sent) != 4 {
		t.Fatal("tries", len(sent))
	}
	if msg := <-sent; msg.Event != "problem" || !strings.Contains(msg.Message, "yt-dlp") {
		t.Fatal(msg)
	}
	var settings Notifications
	b.want(200, "GET", "/notifications", nil, &settings)
	if !strings.Contains(settings.Failure, "503") {
		t.Fatal(settings)
	}
	b.want(200, "POST", "/notifications/test", nil, nil)
	settings = Notifications{}
	b.want(200, "GET", "/notifications", nil, &settings)
	if settings.Failure != "" {
		t.Fatal(settings.Failure)
	}
	w.server.sendNext(ctx, now)
	if len(sent) != 5 {
		t.Fatal("test lost the scheduled problem", len(sent))
	}
}

func TestWebhookDiscordLimit(t *testing.T) {
	var got = make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		var payload struct{ Content string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		got <- payload.Content
	}))
	defer receiver.Close()
	ok, result := deliver(t.Context(), store.Webhook{Address: receiver.URL, Format: "discord", Origin: "https://example.test"}, store.Notice{Event: "video", Count: 80, Messages: []string{strings.Repeat("🎬", 1100)}})
	if !ok {
		t.Fatal(result)
	}
	body := <-got
	if len(utf16.Encode([]rune(body))) > 2000 || !strings.Contains(body, "80 videos") {
		t.Fatal("bad Discord summary")
	}
}

func TestWebhookTestBypassesWait(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	b := w.signedIn()
	sent := make(chan string, 5)
	receiver := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		var msg notification
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		sent <- msg.Event
	}))
	defer receiver.Close()
	b.want(200, "PUT", "/notifications", map[string]any{"address": receiver.URL, "format": "json", "problems": true}, nil)
	w.must(w.store.SetSetting(ctx, "ytdlp_problem", "update failed"))
	now := time.Now().Add(time.Hour)
	w.server.sendNext(ctx, now)
	w.must(w.store.SetSetting(ctx, "ytdlp_problem", ""))
	w.must(w.store.SetSetting(ctx, "ytdlp_problem", "another failure"))
	b.want(200, "POST", "/notifications/test", nil, nil)
	w.server.sendNext(ctx, now.Add(14*time.Minute))
	if len(sent) != 2 || <-sent != "problem" || <-sent != "test" {
		t.Fatal("expected a problem and an immediate test")
	}
	w.server.sendNext(ctx, now.Add(15*time.Minute))
	if len(sent) != 1 || <-sent != "problem" {
		t.Fatal("test changed the wait")
	}
}

func TestWebhookSiteText(t *testing.T) {
	got := make(chan string, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var decoded struct{ Text, Content, Message string }
		if r.Header.Get("Content-Type") == "application/json" {
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Error(err)
			}
			got <- decoded.Text + decoded.Content + decoded.Message
		} else {
			got <- string(data)
		}
	}))
	defer receiver.Close()
	for _, format := range []string{"json", "ntfy", "slack", "discord"} {
		h := store.Webhook{Address: receiver.URL, Origin: "https://example.test", Format: format}
		n := store.Notice{Event: "video", Count: 2, Messages: []string{"# Film\r\nforged\x1b\u202e\u2028<!channel> & [open](https://example.test)", "Second"}}
		ok, why := deliver(t.Context(), h, n)
		if !ok {
			t.Fatal(why)
		}
		body := <-got
		if !strings.Contains(body, "Film  forged   ") || !strings.Contains(body, "\nSecond") {
			t.Errorf("%s kept control characters: %q", format, body)
		}
		if format == "slack" && (!strings.Contains(body, "&lt;!channel&gt; &amp;") || !strings.HasSuffix(body, h.Origin)) {
			t.Error(body)
		}
		if format == "discord" && (!strings.Contains(body, `\# Film`) || !strings.Contains(body, `\[open`) || strings.Contains(body, "(https://") || !strings.HasSuffix(body, h.Origin)) {
			t.Error(body)
		}
	}
	receiver.Close()
	if ok, why := deliver(t.Context(), store.Webhook{Address: receiver.URL}, store.Notice{}); ok || why != "Could not reach the webhook. Check the address and connection." {
		t.Error(why)
	}
}
