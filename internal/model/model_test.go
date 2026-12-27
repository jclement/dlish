package model

import (
	"encoding/json"
	"testing"
)

// Rules are stored as JSON, so an unset condition must stay absent rather than become a value.
func TestEmptyMatchEncodesToNothing(t *testing.T) {
	got, err := json.Marshal(Match{})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{}" {
		t.Fatalf("empty match = %s, want {}", got)
	}
}
