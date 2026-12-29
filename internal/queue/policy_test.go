package queue

import (
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func TestDecide(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	starts := now.Add(5 * time.Hour)
	for name, test := range map[string]struct {
		failure failed
		job     store.Job
		media   model.Media
		show    int64
		wait    time.Duration // zero: a person must decide
		keep    bool
		site    bool
		subs    bool
		hold    bool
		freshen bool
	}{
		"network, first":           {failure: failed{class: model.ErrNetwork}, wait: time.Minute},
		"network, second":          {failure: failed{class: model.ErrNetwork}, job: store.Job{Attempt: 1}, wait: 10 * time.Minute},
		"network, fifth":           {failure: failed{class: model.ErrNetwork}, job: store.Job{Attempt: 4}, wait: 24 * time.Hour},
		"network, sixth":           {failure: failed{class: model.ErrNetwork}, job: store.Job{Attempt: 5}},
		"rate limited":             {failure: failed{class: model.ErrRateLimited}, job: store.Job{Attempt: 5}, wait: 2 * time.Hour, keep: true, site: true},
		"rate limited, fourth":     {failure: failed{class: model.ErrRateLimited}, job: store.Job{Refusals: 3}, wait: 16 * time.Hour, keep: true, site: true},
		"rate limited, like all":   {failure: failed{class: model.ErrRateLimited}, job: store.Job{Refusals: 50, OwnRefusals: 3}, wait: 16 * time.Hour, keep: true, site: true},
		"rate limited, others not": {failure: failed{class: model.ErrRateLimited, isOwn: true}, job: store.Job{Refusals: 4, OwnRefusals: 3}, keep: true, site: true},
		"unknown, was refused":     {failure: failed{class: model.ErrUnknown}, job: store.Job{Refusals: 4}, wait: 10 * time.Minute},
		"network, was refused":     {failure: failed{class: model.ErrNetwork}, job: store.Job{Refusals: 4}, wait: time.Minute},
		"extractor, was refused": {failure: failed{class: model.ErrExtractor}, job: store.Job{Refusals: 9, ErrorClass: model.ErrRateLimited},
			wait: 30 * time.Minute, freshen: true},
		"private, was refused":  {failure: failed{class: model.ErrUnavailable}, show: 1, job: store.Job{Refusals: 9}, wait: 7 * 24 * time.Hour},
		"not live, was refused": {failure: failed{class: model.ErrNotLiveYet}, job: store.Job{Refusals: 9}, wait: 15 * time.Minute, keep: true},
		"a search refused":      {failure: failed{class: model.ErrRateLimited}, job: store.Job{Kind: store.JobSubtitles}, wait: 2 * time.Hour, keep: true, site: true},
		"a subtitle file refused": {failure: failed{class: model.ErrRateLimited, onlySubtitles: true},
			job: store.Job{Kind: store.JobSubtitles}, wait: 2 * time.Hour, keep: true, subs: true},
		"needs login":              {failure: failed{class: model.ErrNeedsLogin}},
		"members only":             {failure: failed{class: model.ErrMembersOnly}},
		"unavailable":              {failure: failed{class: model.ErrUnavailable}},
		"unavailable, of a show":   {failure: failed{class: model.ErrUnavailable}, show: 1, job: store.Job{Attempt: 1}, wait: 7 * 24 * time.Hour},
		"unavailable, twice":       {failure: failed{class: model.ErrUnavailable}, show: 1, job: store.Job{Attempt: 2}},
		"unsupported":              {failure: failed{class: model.ErrUnsupported}},
		"blocked":                  {failure: failed{class: model.ErrBlocked}},
		"not live, no start":       {failure: failed{class: model.ErrNotLiveYet}, wait: 15 * time.Minute, keep: true},
		"not live, start known":    {failure: failed{class: model.ErrNotLiveYet}, media: model.Media{StartsAt: starts}, wait: 5 * time.Hour, keep: true},
		"not live, start is past":  {failure: failed{class: model.ErrNotLiveYet}, media: model.Media{StartsAt: now.Add(-time.Hour)}, wait: 15 * time.Minute, keep: true},
		"disk full":                {failure: failed{class: model.ErrDiskFull}, wait: 5 * time.Minute, keep: true, hold: true},
		"extractor":                {failure: failed{class: model.ErrExtractor}, wait: 30 * time.Minute, freshen: true},
		"extractor, after network": {failure: failed{class: model.ErrExtractor}, job: store.Job{Attempt: 2, ErrorClass: model.ErrNetwork}, wait: 30 * time.Minute, freshen: true},
		"extractor, again":         {failure: failed{class: model.ErrExtractor}, job: store.Job{Attempt: 1, ErrorClass: model.ErrExtractor}},
		"unknown":                  {failure: failed{class: model.ErrUnknown}, wait: 10 * time.Minute},
		"unknown, again":           {failure: failed{class: model.ErrUnknown}, job: store.Job{Attempt: 1}},
		"not mounted":              {failure: failed{class: model.ErrUnknown, waitOnly: true}, job: store.Job{Attempt: 5}, wait: 5 * time.Minute, keep: true},
		"gave up":                  {failure: failed{class: model.ErrUnknown, final: true}},
		"disk full, sealed": {failure: failed{class: model.ErrDiskFull}, job: store.Job{Site: store.RecordingSite},
			media: model.Media{Recording: &model.Recording{Finish: true}}, wait: 5 * time.Minute, keep: true, hold: true},
	} {
		t.Run(name, func(t *testing.T) {
			got := defaultSchedule.decide(test.failure, test.job, store.Item{Media: test.media, ShowID: test.show}, now)
			wait := time.Duration(0)
			if !got.RunAfter.IsZero() {
				wait = got.RunAfter.Sub(now)
			}
			if wait != test.wait || got.KeepAttempts != test.keep || got.pauseSite.IsZero() == test.site || got.pauseSubtitles.IsZero() == test.subs || got.holdForDisk != test.hold || got.freshen != test.freshen {
				t.Errorf("wait %s, verdict %+v", wait, got)
			}
		})
	}
}

func TestSiteKey(t *testing.T) {
	for host, want := range map[string]string{
		"youtube.com": "youtube.com", "music.youtube.com": "youtube.com", "Artist.Example.com": "example.com",
		"www.bbc.co.uk": "bbc.co.uk", "media.ccc.de": "ccc.de", "youtu.be": "youtu.be", "": "unknown",
		"192.0.2.1": "192.0.2.1", "2001:db8::1": "2001:db8::1", "localhost": "localhost",
	} {
		if got := siteKey(host); got != want {
			t.Errorf("siteKey(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestProgressNeverGoesBackwards(t *testing.T) {
	down := func(file string, done, total int64) model.Progress {
		return model.Progress{Stage: StageDownload, File: file, Downloaded: done, Total: total}
	}
	var m meter
	if _, started := m.read(); started {
		t.Error("progress before anything started")
	}
	m.begin(false)
	m.update(model.Progress{Stage: StageMerge})
	if got, _ := m.read(); got.Stage != StageDownload {
		t.Errorf("before the download it says %s", got.Stage)
	}
	last := -1.0
	for _, update := range []model.Progress{
		down("video", 0, 1000), down("video", 500, 1000), down("video", 400, 2000), down("video", 2000, 2000),
		down("audio", 0, 100), down("audio", 50, 0), down("audio", 100, 100), down("extra", 0, 10), down("extra", 10, 10),
		{Stage: StageMerge},
	} {
		m.update(update)
		got, _ := m.read()
		if got.Percent < last || got.Percent > 100 {
			t.Errorf("after %+v: %.1f%% follows %.1f%%", update, got.Percent, last)
		}
		last = got.Percent
	}
	if got, _ := m.read(); got.Stage != StageMerge || got.Downloaded != 2110 || last < 95 {
		t.Errorf("at the end: %+v", got)
	}
	m.begin(true)
	m.update(down("audio", 50, 100))
	if got, _ := m.read(); got.Percent < 49 || got.Percent > 50 {
		t.Errorf("half of an audio download is %.1f%%", got.Percent)
	}
}
