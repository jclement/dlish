// What to do about each kind of failure: the table in docs/design/01, section 3.
package queue

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// schedule holds every waiting time, so that tests can shorten them.
type schedule struct {
	discard   time.Duration
	stall     time.Duration
	live      []time.Duration
	poll      time.Duration   // how often to look for jobs whose time has come
	network   []time.Duration // before each further try
	unknown   time.Duration   // one more try for a failure dlish does not know
	sitePause time.Duration
	// refused is before each further try of a job that its site refused; the last one repeats. Each is longer than
	// sitePause, so that other jobs go first when the pause ends, and one that is always refused cannot hold them up.
	refused []time.Duration
	// searchGaps is how many of the usual gaps, about 30 seconds in all, come after a search for subtitles that was
	// one of many. Such searches take moments, and would ask a site more often than downloads ever do.
	searchGaps int
	// signIn is how long searches leave a site alone that wants a signed-in account for one after another.
	signIn time.Duration
	// extractor is the longest wait for an update check, which normally ends it much sooner. It
	// outlasts the updater's own limit of 20 minutes.
	extractor time.Duration
	soon      time.Duration // when there is nothing to wait for but a moment's calm
	notMounted,
	notLive time.Duration
	recheck time.Duration // for a video of a show that is private or gone
	health  time.Duration // how often to look at the libraries' disks
	tidy    time.Duration // how often to look for videos that subscriptions no longer keep
	// breath is the pause between two videos when many are deleted, so that a network share and the downloads
	// get their turn.
	breath time.Duration
}

var defaultSchedule = schedule{
	discard: 15 * time.Second, stall: 5 * time.Minute, live: []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 2 * time.Minute},
	poll:       5 * time.Second,
	network:    []time.Duration{time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour},
	unknown:    10 * time.Minute,
	sitePause:  time.Hour,
	refused:    []time.Duration{2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour},
	searchGaps: 4,
	signIn:     24 * time.Hour,
	extractor:  30 * time.Minute,
	soon:       time.Minute,
	notMounted: 5 * time.Minute,
	notLive:    15 * time.Minute,
	recheck:    7 * 24 * time.Hour,
	health:     time.Minute,
	tidy:       time.Hour,
	breath:     100 * time.Millisecond,
}

// maxAttempts stops a job that keeps failing in changing ways, or that crashes dlish each time.
const maxAttempts = 6

// maxOwnRefusals stops a job that its site refused this often while it answered others in between. A site that
// refuses everything is waited for, however long that takes: that is about dlish and not about any video.
const maxOwnRefusals = 4

// rechecks is how often a video of a show that is private or gone gets another try.
const rechecks = 2

// refusalsToHold is how many jobs of a kind in a row a site refuses without a signed-in account before the
// rest of the show waits for a person, or its searches for subtitles for a day.
const refusalsToHold = 3

// failed is a failure with everything needed to decide on it.
type failed struct {
	class  model.ErrorClass
	text   string // a sentence for a person
	detail string // yt-dlp's own words
	// waitOnly marks trouble that is nobody's failure and goes away by itself, such as a disk that is
	// not mounted.
	waitOnly bool
	final    bool // trying again is pointless
	// onlySubtitles marks trouble with a subtitle file alone, which says nothing about downloads.
	onlySubtitles bool
	// isOwn marks a refusal that is about this very video: see store.AnsweredOthers.
	isOwn bool
}

// errGaveUp ends a job that crashes dlish or fails in changing ways.
var errGaveUp = errors.New("dlish was interrupted or failed on this too many times, so it stopped trying")

// explain turns any error of a run into a failure a person can read.
func explain(err error) failed {
	var engine *ytdlp.Error
	var check *filing.CheckError
	switch {
	case errors.As(err, &engine):
		return failed{class: engine.Class, text: engine.Message, detail: engine.Raw, onlySubtitles: engine.OnlySubtitles}
	case errors.Is(err, errGaveUp):
		return failed{class: model.ErrUnknown, text: Sentence(err), final: true}
	case errors.Is(err, filing.ErrVideoGone):
		return failed{class: model.ErrUnknown, text: Sentence(err) + " So dlish did not add any subtitles.", final: true}
	case errors.Is(err, filing.ErrNotMounted):
		return failed{class: model.ErrUnknown, waitOnly: true,
			text: "The library's disk does not seem to be mounted: its " + filing.MarkerName + " file is missing. dlish waits until it is back."}
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return failed{class: model.ErrDiskFull, text: "The disk is full.", detail: err.Error()}
	case errors.As(err, &check):
		return failed{class: model.ErrUnknown, waitOnly: true, text: check.Error()}
	case errors.Is(err, filing.ErrCollision):
		return failed{class: model.ErrUnknown, detail: err.Error(),
			text: "A different file already has this name, and dlish never overwrites. Move that file away, then try again."}
	}
	return failed{class: model.ErrUnknown, text: err.Error()}
}

// verdict is what to record, and what to do beyond this job.
type verdict struct {
	store.Failure
	pauseSite time.Time // when its jobs may start again; zero for no pause
	// pauseSubtitles is the same for only its searches for subtitles.
	pauseSubtitles time.Time
	holdForDisk    bool
	freshen        bool // look for a newer yt-dlp, then try again
}

// decide applies the table. previous is the class of the job's last failure.
func (s schedule) decide(failure failed, job store.Job, item store.Item, now time.Time) verdict {
	result := verdict{Failure: store.Failure{Class: failure.class, Text: failure.text, Detail: failure.detail}}
	wait := func(delay time.Duration) { result.RunAfter = now.Add(delay) }
	if failure.waitOnly {
		wait(s.notMounted)
		result.KeepAttempts = true
		return result
	}
	if failure.final {
		return result
	}
	switch failure.class {
	case model.ErrRateLimited:
		// Only searches are held back by what only they need.
		if job.Kind == store.JobSubtitles && failure.onlySubtitles {
			result.pauseSubtitles = now.Add(s.sitePause)
		} else {
			result.pauseSite = now.Add(s.sitePause)
		}
		result.KeepAttempts, result.IsRefusal, result.IsOwn = true, true, failure.isOwn
		if failure.isOwn && job.OwnRefusals+1 >= maxOwnRefusals {
			result.Text += " It let dlish have others in between, so dlish has stopped trying this one."
		} else {
			wait(s.refused[min(job.Refusals, len(s.refused)-1)])
		}
	case model.ErrNotLiveYet:
		wait(s.notLive)
		if item.Media.StartsAt.After(result.RunAfter) || job.Site == store.RecordingSite && item.Media.StartsAt.After(now) {
			result.RunAfter = item.Media.StartsAt
		}
		result.KeepAttempts = true
	case model.ErrDiskFull:
		wait(s.notMounted)
		result.KeepAttempts, result.holdForDisk = true, job.Site != store.RecordingSite || item.Media.Recording != nil && item.Media.Recording.Finish
	case model.ErrNetwork:
		if job.Attempt < len(s.network) {
			wait(s.network[job.Attempt])
		}
	case model.ErrExtractor:
		// Once only: the class of the last failure says whether this was the second try.
		if job.ErrorClass != model.ErrExtractor && job.Attempt+1 < maxAttempts {
			wait(s.extractor)
			result.freshen = true
		}
	case model.ErrUnavailable:
		// Nobody is waiting for one video of a whole channel, and some are only private for a while.
		if item.ShowID != 0 && job.Kind != store.JobSubtitles && job.Attempt < rechecks {
			wait(s.recheck)
		}
	case model.ErrUnknown:
		if job.Attempt == 0 {
			wait(s.unknown)
		}
	}
	return result
}

var retryAfter = regexp.MustCompile(`(?im)retry-after:\s*([^\r\n]+)`)

func (s schedule) liveWait(f failed, attempt int, grew bool, now time.Time) verdict {
	if grew {
		attempt = 0
	}
	next := now.Add(s.live[min(attempt, len(s.live)-1)])
	v := verdict{freshen: f.class == model.ErrExtractor, Failure: store.Failure{Class: f.class, Text: f.text, Detail: f.detail, ResetAttempts: grew, RunAfter: next}}
	if f.class == model.ErrRateLimited {
		v.RunAfter = now.Add(10 * time.Minute)
		if match := retryAfter.FindStringSubmatch(f.detail); match != nil {
			if seconds, err := strconv.ParseInt(match[1], 10, 32); err == nil && seconds > 0 {
				v.RunAfter = now.Add(time.Duration(seconds) * time.Second)
			} else if when, err := http.ParseTime(match[1]); err == nil && when.After(now) {
				v.RunAfter = when
			}
		}
		v.pauseSite = v.RunAfter
	}
	return v
}
