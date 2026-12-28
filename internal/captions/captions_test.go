package captions

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const second = time.Second

func TestRead(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		file string
		want []Cue
	}{
		"srt with Windows line ends and a byte order mark": {
			"\ufeff1\r\n00:00:01,000 --> 00:00:02,500\r\nOne\r\nTwo\r\n\r\n2\r\n01:00:03,000 --> 01:00:04,000\r\nThree\r\n",
			[]Cue{{second, 2500 * time.Millisecond, "One\nTwo"}, {time.Hour + 3*second, time.Hour + 4*second, "Three"}}},
		"vtt with settings and no hours": {
			"WEBVTT\n\nNOTE hello\n\nSTYLE\n::cue { color: red }\n\n00:01.000 --> 00:02.000 align:start position:0%\nHi\n",
			[]Cue{{second, 2 * second, "Hi"}}},
		"markup is dropped and text that only looks like it stays": {
			"00:00:01,000 --> 00:00:02,000\n<i>a</i> <script src=x>b</script> 1 < 2 &lt;b&gt; {\\an8}up\n",
			[]Cue{{second, 2 * second, "a b 1 < 2 <b> up"}}},
		"damage is passed over": {
			"x\n00:00:0 --> what\nno\n\n00:00:05,000 --> 00:00:01,000\nbackwards\n\n00:00:07,000 --> 00:00:08,000\nyes",
			[]Cue{{7 * second, 8 * second, "yes"}}},
		"scrolling lines are said once": {
			"00:00:01,000 --> 00:00:03,000\nfirst line\n\n00:00:03,000 --> 00:00:03,010\nfirst line\n\n" +
				"00:00:03,010 --> 00:00:05,000\nfirst line\nsecond line\n\n00:00:05,000 --> 00:00:05,010\nsecond line\n",
			[]Cue{{second, 3010 * time.Millisecond, "first line"}, {3010 * time.Millisecond, 5010 * time.Millisecond, "second line"}}},
		"a blank line before the text, as YouTube writes after a silence": {
			"1\n00:00:18,800 --> 00:00:21,790\n\nnow we begin\n\n2\n00:00:21,790 --> 00:00:21,800\nnow we begin\n \n\n" +
				"3\n00:00:21,800 --> 00:00:25,000\nnow we begin\nand go on\n",
			[]Cue{{18800 * time.Millisecond, 21800 * time.Millisecond, "now we begin"}, {21800 * time.Millisecond, 25 * second, "and go on"}}},
		"an empty cue does not swallow the next": {
			"1\n00:00:01,000 --> 00:00:02,000\n\n2\n00:00:03,000 --> 00:00:04,000\ntwo\n\n" +
				"00:00:05,000 --> 00:00:06,000\n\n00:00:07,000 --> 00:00:08,000\nfour\n\n9\n00:00:09,000 --> 00:00:10,000\n\n",
			[]Cue{{3 * second, 4 * second, "two"}, {7 * second, 8 * second, "four"}}},
		"a chorus sung twice stays": {
			"00:00:01,000 --> 00:00:02,000\nla\n\n00:00:09,000 --> 00:00:10,000\nla\n",
			[]Cue{{second, 2 * second, "la"}, {9 * second, 10 * second, "la"}}},
	} {
		got, err := Read(strings.NewReader(test.file))
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	if _, err := Read(strings.NewReader(strings.Repeat("a", maxBytes+1))); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a huge file: %v", err)
	}
}

func TestWriteVTT(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	if err := WriteVTT(&out, []Cue{{second, 90*time.Minute + 1500*time.Millisecond, "<b onclick=x> & a --> b"}}); err != nil {
		t.Fatal(err)
	}
	want := "WEBVTT\n\n00:00:01.000 --> 01:30:01.500\n&lt;b onclick=x&gt; &amp; a --&gt; b\n\n"
	if out.String() != want {
		t.Errorf("got %q", out.String())
	}
}

func FuzzRead(f *testing.F) {
	f.Add("1\n00:00:01,000 --> 00:00:02,000\n<i>a</i>\n00:00:01,000 --> 00:00:02,000\n")
	f.Fuzz(func(t *testing.T, file string) {
		cues, err := Read(strings.NewReader(file))
		if err != nil {
			return
		}
		var out strings.Builder
		if err := WriteVTT(&out, cues); err != nil {
			t.Fatal(err)
		}
		again, err := Read(strings.NewReader(out.String()))
		if err != nil || len(again) > len(cues) {
			t.Fatalf("%d cues became %d: %v", len(cues), len(again), err)
		}
		for _, cue := range cues {
			if strings.Contains(cue.Text, "\n\n") || cue.End <= cue.Start {
				t.Fatalf("a cue that breaks the file: %+v", cue)
			}
		}
	})
}
