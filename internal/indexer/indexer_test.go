package indexer

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/captions"
)

func TestPassages(t *testing.T) {
	cue := func(at int, text string) captions.Cue {
		start := time.Duration(at) * time.Second
		return captions.Cue{Start: start, End: start + time.Second, Text: text}
	}
	var cues []captions.Cue
	for at := range 10 {
		cues = append(cues, cue(at, "a line"))
	}
	cues = append(cues, cue(60, "after a silence"), cue(61, strings.Repeat("long ", 60)), cue(62, "the end"))
	var sizes []int
	for _, passage := range passagesOf(cues) {
		sizes = append(sizes, len(passage.Lines))
	}
	if want := []int{8, 2, 2, 1}; !slices.Equal(sizes, want) {
		t.Errorf("passages of %v lines, want %v", sizes, want)
	}
}
