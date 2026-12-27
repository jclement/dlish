//go:build live

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/api"
)

// liveLink is a 33 second trailer under a Creative Commons licence.
const liveLink = "https://commons.wikimedia.org/wiki/File:Big_Buck_Bunny_Trailer_400p.ogv"

// TestLive takes one short, freely licensed video from a link to a library, with the real yt-dlp,
// ffmpeg and network. Run it by hand: go test -tags live -run TestLive ./internal/app
func TestLive(t *testing.T) {
	address, stop := serve(t, testConfig(t))
	defer func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	}()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 3 * time.Minute}
	call := func(method, path string, body, data any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		request, err := http.NewRequest(method, address+"/api/v1"+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		content, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %s", method, path, content)
		}
		if err := json.Unmarshal(content, &struct{ Data any }{data}); err != nil {
			t.Fatal(err)
		}
	}
	var found api.Lookup
	var item api.Item
	call("POST", "/setup", api.Credentials{Username: "sam", Password: "correct horse"}, nil)
	call("POST", "/lookup", api.LookupRequest{URL: liveLink}, &found)
	call("POST", "/items", api.AddRequest{LookupID: found.ID}, &item)
	for deadline := time.Now().Add(3 * time.Minute); item.State != "have"; time.Sleep(time.Second) {
		if time.Now().After(deadline) || item.Job != nil && item.Job.State == "needs_user" {
			t.Fatalf("not filed: %+v", item.Job)
		}
		call("GET", fmt.Sprintf("/items/%d", item.ID), nil, &item)
	}
	for _, file := range item.Files {
		info, err := os.Stat(file.Path)
		if err != nil || info.Size() != file.SizeBytes {
			t.Errorf("%s: %v, %v", file.Path, info, err)
		}
		if file.Kind == "media" && !strings.HasSuffix(file.Path, found.Destination.FileName) {
			t.Errorf("filed at %s, promised %s", file.Path, found.Destination.FileName)
		}
	}
}
