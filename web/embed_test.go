package web

import (
	"io/fs"
	"testing"
)

// Holds with and without a web build, which is the point: neither state may break the server.
func TestFilesAlwaysHasAPage(t *testing.T) {
	page, err := fs.ReadFile(Files(), "index.html")
	if err != nil {
		t.Fatalf("reading index.html: %v", err)
	}
	if len(page) == 0 {
		t.Fatal("index.html is empty")
	}
}
