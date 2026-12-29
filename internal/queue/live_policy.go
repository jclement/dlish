package queue

import (
	"regexp"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

type liveEvent int

const (
	beginLive liveEvent = iota
	siteAnswer
	captureEnded
	noAnswer
	localFailure
	stopLive
)

type liveAction string

const (
	askSite     liveAction = "ask"
	takeTracks  liveAction = "capture"
	sealTracks  liveAction = "seal"
	sealPartial liveAction = "seal partial"
	retryStream liveAction = "wait"
	askPerson   liveAction = "needs a person"
	giveUp      liveAction = "give up"
)

type liveInput struct {
	event                                     liveEvent
	now, runningSince, start                  time.Time
	status                                    model.LiveStatus
	usable, recorded, behind, rechecked, grew bool
	failure                                   failed
	attempt                                   int
	recording                                 model.Recording
}

type livePlan struct {
	action    liveAction
	recording model.Recording
	verdict   verdict
}

var goneStream = regexp.MustCompile(`(?i)private video|(?:video|event|stream) (?:is |was |has been )?(?:private|deleted|removed|cancelled|canceled|terminated)|no longer available|does not exist|HTTP Error (404|410)\b`)

// decideLive owns the recording clock and the decision after every probe
// and capture. Only an actual answer can add to the evidence of an end.
func (s schedule) decideLive(in liveInput) livePlan {
	rec, now, f := in.recording, in.now, in.failure
	result := func(a liveAction) livePlan { return livePlan{action: a, recording: rec} }
	end := func(text string) livePlan {
		p := result(giveUp)
		p.verdict.Failure = store.Failure{Class: model.ErrUnavailable, Text: text}
		return p
	}
	if in.event == stopLive {
		return result(sealTracks)
	}
	if rec.Until.IsZero() && rec.Scheduled.IsZero() && in.event == beginLive && !in.start.IsZero() {
		rec.Until = in.start.Add(liveLimit)
		if !in.recorded && !rec.Until.After(now) {
			rec.Late = true
			rec.Until = now.Add(liveLimit)
		}
	}
	deadline := rec.Until
	if !in.recorded && !rec.Scheduled.IsZero() {
		cutoff := rec.Scheduled.Add(72 * time.Hour)
		if !now.Before(cutoff) {
			return end("The stream did not start within three days of its scheduled time.")
		}
		if deadline.IsZero() || cutoff.Before(deadline) {
			deadline = cutoff
		}
	}
	wait := func() livePlan {
		if f.class == "" {
			f = failed{class: model.ErrNetwork, text: "The recording was interrupted. dlish will check again."}
		}
		p := result(retryStream)
		p.verdict = s.liveWait(f, in.attempt, in.grew, now)
		if !deadline.IsZero() && deadline.Before(p.verdict.RunAfter) {
			p.verdict.RunAfter = deadline
		}
		return p
	}
	person := func() livePlan {
		p := result(askPerson)
		p.verdict.Failure = store.Failure{Class: f.class, Text: f.text, Detail: f.detail}
		return p
	}
	// A local failure can prevent reading even the formats or the finish
	// marker. At the limit we need help, not another attempt to seal.
	if in.event == localFailure {
		rec.LastOdd = time.Time{}
		if rec.LocalSince.IsZero() {
			rec.LocalSince = now
		}
		limit := rec.LocalSince.Add(24 * time.Hour)
		if deadline.IsZero() || limit.Before(deadline) {
			deadline = limit
		}
		if !now.Before(deadline) {
			return person()
		}
		return wait()
	}
	if in.event == captureEnded || in.event == noAnswer {
		rec.LocalSince = time.Time{}
	}
	if !deadline.IsZero() && !now.Before(deadline) {
		if in.recorded {
			return result(sealPartial)
		}
		return end("The recording reached its time limit without receiving any video.")
	}
	if in.event == beginLive {
		return result(askSite)
	}

	// A gap between questions is not evidence. In particular a restart,
	// sleep, a site pause or a network outage earns no time.
	previous := rec.LastOdd
	rec.LastOdd = time.Time{}
	switch f.class {
	case model.ErrNeedsLogin, model.ErrMembersOnly:
		return person()
	case model.ErrDiskFull:
		if in.recorded {
			return result(sealPartial)
		}
		return wait()
	case model.ErrRateLimited:
		return wait()
	}
	switch in.event {
	case noAnswer:
		return wait()
	case captureEnded:
		if f.class != "" {
			return wait()
		}
		if in.status == model.LivePost {
			if in.recorded && !in.behind {
				return result(sealTracks)
			}
			return wait()
		}
		return result(askSite)
	}

	if in.status == model.LiveWas || in.status == model.LiveNone {
		if !in.recorded {
			return end("The stream ended before recording could start. Check for a replay.")
		}
		if in.behind {
			return result(sealPartial)
		}
		return result(sealTracks)
	}
	if in.status == model.LiveUpcoming && !in.recorded {
		rec.GoneCount, rec.GoneSince = 0, time.Time{}
		if !in.start.IsZero() {
			rec.Scheduled = in.start
		}
		if !rec.Scheduled.IsZero() && !now.Before(rec.Scheduled.Add(72*time.Hour)) {
			return end("The stream did not start within three days of its scheduled time.")
		}
		f = failed{class: model.ErrNotLiveYet, text: "Waiting for the stream to start."}
		p := wait()
		p.verdict.KeepAttempts = true
		p.verdict.RunAfter = now.Add(s.notLive)
		if rec.Scheduled.After(now) {
			p.verdict.RunAfter = rec.Scheduled
		}
		if !rec.Scheduled.IsZero() && rec.Scheduled.Add(72*time.Hour).Before(p.verdict.RunAfter) {
			p.verdict.RunAfter = rec.Scheduled.Add(72 * time.Hour)
		}
		return p
	}
	if in.usable && (in.status == model.LiveNow || in.status == model.LivePost) {
		rec.OddCount, rec.OddFor = 0, 0
		rec.GoneCount, rec.GoneSince = 0, time.Time{}
		if rec.Until.IsZero() || !in.recorded && !rec.Late && !in.start.IsZero() && now.Sub(in.start) >= liveLimit {
			rec.Until = now.Add(liveLimit)
			if !in.start.IsZero() && in.start.Before(now) {
				if now.Sub(in.start) < liveLimit {
					rec.Until = in.start.Add(liveLimit)
				} else if in.recorded {
					return result(sealPartial)
				} else {
					rec.Late = true
				}
			}
		}
		if in.rechecked && in.status == model.LiveNow {
			return wait()
		}
		return result(takeTracks)
	}

	// The site answered, but its story or its formats don't fit the recording.
	rec.LastOdd = now
	rec.OddCount++
	if gap := now.Sub(previous); !previous.Before(in.runningSince) && gap > 0 && gap <= 3*time.Minute {
		rec.OddFor += gap
	}
	if in.recorded {
		if rec.OddCount >= 6 && rec.OddFor >= time.Hour {
			if !in.behind {
				return result(sealTracks)
			}
			return result(sealPartial)
		}
		return wait()
	}
	if goneStream.MatchString(f.detail) {
		if rec.GoneCount == 0 {
			rec.GoneSince = now
		}
		rec.GoneCount++
		if rec.GoneCount >= 3 && now.Sub(rec.GoneSince) >= 30*time.Minute {
			return end("The site keeps saying the stream is private, deleted or cancelled.")
		}
		return wait()
	}
	rec.GoneCount, rec.GoneSince = 0, time.Time{}
	if in.start.IsZero() || !rec.Scheduled.IsZero() || now.Sub(in.start) < 15*time.Minute {
		return wait()
	}
	if f.class == model.ErrUnsupported {
		return person()
	}
	return wait()
}
