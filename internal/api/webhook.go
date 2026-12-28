package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/jclement/dlish/internal/store"
)

func publicWebhook(h store.Webhook) Notifications {
	return Notifications{Saved: h.Address != "", Format: h.Format, Problems: h.Problems, Videos: h.Videos, Failure: h.Failure}
}

func (s *Server) notifications(_ http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	h, err := s.Store.Webhook(ctx)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "GET":
		return publicWebhook(h), nil
	case "DELETE":
		h = store.Webhook{Generation: h.Generation, Format: "json", Problems: true}
	case "PUT":
		change, err := decode[NotificationChange](r)
		if err != nil {
			return nil, invalid("Check the notification settings.")
		}
		if change.Address != "" {
			h.Address = strings.TrimSpace(change.Address)
		}
		if !webAddress(h.Address, false) {
			return nil, invalid("Enter an HTTP or HTTPS webhook address.")
		}
		if change.Origin != "" && !webAddress(change.Origin, true) {
			return nil, invalid("Check the address of dlish.")
		}
		switch change.Format {
		case "json", "ntfy", "discord", "slack":
		default:
			return nil, invalid("Choose a notification format.")
		}
		if !h.Problems || h.Disks == "" || change.Address != "" {
			h.Disks = s.diskProblems()
		}
		h.Origin, h.Format, h.Problems, h.Videos = change.Origin, change.Format, change.Problems, change.Videos
	}
	h.Failure = ""
	return publicWebhook(h), s.Store.SaveWebhook(ctx, h)
}

func webAddress(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return !origin || raw == u.Scheme+"://"+u.Host
}

func (s *Server) testNotification(_ http.ResponseWriter, r *http.Request) (any, error) {
	h, err := s.Store.Webhook(r.Context())
	if err != nil {
		return nil, err
	}
	if h.Address == "" {
		return nil, invalid("Save a webhook address first.")
	}
	ok, result := deliver(r.Context(), h, store.Notice{Event: "test", Messages: []string{"This is a test from dlish."}, Created: time.Now().Unix()})
	if ok && h.Failure != "" {
		return result, s.Store.ClearWebhookFailure(r.Context(), h)
	}
	return result, nil
}

func (s *Server) diskProblems() string {
	health := s.Queue.Health()
	if health == nil {
		return ""
	}
	ids := []int64{}
	for id, state := range health {
		if state.Problem != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	b, _ := json.Marshal(ids)
	return string(b)
}

func (s *Server) sendNotifications(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.sendNext(ctx, now)
		}
	}
}

func (s *Server) sendNext(ctx context.Context, now time.Time) {
	h, err := s.Store.Webhook(ctx)
	if err != nil || h.Address == "" {
		return
	}
	if h.Problems {
		_ = s.Store.NoticeDisks(ctx, h, s.diskProblems())
	}
	n, err := s.Store.NextNotice(ctx, h, now)
	if err != nil || n.Count == 0 {
		return
	}
	ok, result := deliver(ctx, h, n)
	if ctx.Err() != nil {
		return
	}
	if ok {
		result = ""
	}
	_ = s.Store.FinishNotice(ctx, h, n, result, now)
}

type notification struct {
	Event   string    `json:"event"`
	Title   string    `json:"title"`
	Message string    `json:"message"`
	Link    string    `json:"link"`
	Time    time.Time `json:"time"`
}

func deliver(ctx context.Context, h store.Webhook, n store.Notice) (bool, string) {
	// Only the sender can start a new line in a batch.
	lines := make([]string, len(n.Messages))
	for i, name := range n.Messages {
		lines[i] = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
				return ' '
			}
			return r
		}, name)
	}
	msg := notification{Event: n.Event, Title: "dlish needs attention", Message: strings.Join(lines, "\n"), Link: h.Origin, Time: time.Unix(n.Created, 0).UTC()}
	switch n.Event {
	case "test":
		msg.Title = "dlish test"
	case "video":
		msg.Title = "New video in dlish"
		if n.Count > 1 {
			msg.Title = "New videos in dlish"
			msg.Message = fmt.Sprintf("%d videos downloaded.\n%s", n.Count, msg.Message)
		}
	default:
		if n.Count > 1 {
			msg.Message = fmt.Sprintf("%d problems.\n%s", n.Count, msg.Message)
		}
	}
	text := msg.Title + "\n" + msg.Message
	switch h.Format {
	case "slack":
		text = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
	case "discord":
		var escaped strings.Builder
		for _, r := range text {
			if strings.ContainsRune("\\`*_~|[]()<>#+-!:./", r) {
				escaped.WriteByte('\\')
			}
			escaped.WriteRune(r)
		}
		text = escaped.String()
	}
	if msg.Link != "" {
		text += "\n" + msg.Link
	}
	var payload any = msg
	switch h.Format {
	case "discord":
		// Leave room for an ellipsis without splitting a supplementary character.
		units := 0
		for i, r := range text {
			units += utf16.RuneLen(r)
			if units > 1999 {
				text = text[:i] + "…"
				break
			}
		}
		payload = map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}}
	case "slack":
		payload = map[string]any{"text": text, "mrkdwn": false, "unfurl_links": false, "unfurl_media": false}
	}
	body, _ := json.Marshal(payload)
	if h.Format == "ntfy" {
		body = []byte(msg.Message)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", h.Address, bytes.NewReader(body))
	if err != nil {
		return false, "Check the webhook address."
	}
	req.Header.Set("Content-Type", "application/json")
	if h.Format == "ntfy" {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("Title", msg.Title)
		if msg.Link != "" {
			req.Header.Set("Click", msg.Link)
		}
	}
	// An owner may use a local receiver. Never forward a secret to a
	// redirect or return HTTP errors that include the request URL.
	client := http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "Could not reach the webhook. Check the address and connection."
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, fmt.Sprintf("The webhook accepted the message (HTTP %d).", resp.StatusCode)
	}
	return false, fmt.Sprintf("The webhook returned HTTP %d. The message was not accepted.", resp.StatusCode)
}
