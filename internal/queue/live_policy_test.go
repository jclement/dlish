package queue

import (
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func TestRecordingDecision(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	hour := now.Add(-time.Hour)
	scheduled := model.Recording{Scheduled: hour}
	expired := model.Recording{Until: now}
	overdue := model.Recording{Scheduled: now.Add(-72 * time.Hour)}
	odd := model.Recording{OddCount: 5, OddFor: 58 * time.Minute, LastOdd: now.Add(-2 * time.Minute)}
	missing := failed{class: model.ErrUnsupported}
	network := failed{class: model.ErrNetwork}
	private := failed{class: model.ErrUnavailable, detail: "This video is private"}
	deleted := failed{class: model.ErrUnavailable, detail: "This video has been deleted"}
	cancelled := failed{class: model.ErrUnknown, detail: "This event was cancelled"}
	full := failed{class: model.ErrDiskFull}
	limited := failed{class: model.ErrRateLimited}
	login := failed{class: model.ErrNeedsLogin}
	tests := []struct {
		sentence string
		in       liveInput
		want     liveAction
	}{
		{"The first step is to ask the site.", liveInput{event: beginLive}, askSite},
		{"A restart with parts checks the site too.", liveInput{event: beginLive, recorded: true}, askSite},
		{"A person can stop short without a warning.", liveInput{event: stopLive, recorded: true, behind: true}, sealTracks},
		{"The time limit marks even a caught-up recording.", liveInput{recording: expired, recorded: true}, sealPartial},
		{"A time limit with nothing to file ends the job.", liveInput{recording: expired}, giveUp},
		{"A live answer with both formats starts capture.", liveInput{event: siteAnswer, status: model.LiveNow, usable: true}, takeTracks},
		{"A scheduled stream can start late.", liveInput{event: siteAnswer, status: model.LiveNow, usable: true, recording: scheduled}, takeTracks},
		{"A late recording resumes while it is behind.", liveInput{event: siteAnswer, status: model.LiveNow, usable: true, recorded: true, behind: true}, takeTracks},
		{"A live stream at the edge keeps recording.", liveInput{event: siteAnswer, status: model.LiveNow, usable: true, recorded: true}, takeTracks},
		{"A clean live exit asks the site again.", liveInput{event: captureEnded, status: model.LiveNow, recorded: true}, askSite},
		{"A clean exit without a single piece asks again.", liveInput{event: captureEnded, status: model.LiveNow}, askSite},
		{"A false end waits before restarting.", liveInput{event: siteAnswer, status: model.LiveNow, usable: true, rechecked: true, recorded: true}, retryStream},
		{"A live failure with pieces keeps them.", liveInput{event: captureEnded, status: model.LiveNow, recorded: true, failure: network}, retryStream},
		{"A failure before any pieces retries too.", liveInput{event: captureEnded, status: model.LiveNow, failure: network}, retryStream},
		{"A post-live pair can supply the tail.", liveInput{event: siteAnswer, status: model.LivePost, usable: true, recorded: true, behind: true}, takeTracks},
		{"Static DASH checks for final pieces even at the old edge.", liveInput{event: siteAnswer, status: model.LivePost, usable: true, recorded: true}, takeTracks},
		{"Missing post-live formats do not cut the film short.", liveInput{event: siteAnswer, status: model.LivePost, recorded: true, behind: true, failure: missing}, retryStream},
		{"A post-live failure while behind waits.", liveInput{event: captureEnded, status: model.LivePost, recorded: true, behind: true, failure: network}, retryStream},
		{"A post-live failure at the old edge waits too.", liveInput{event: captureEnded, status: model.LivePost, recorded: true, failure: network}, retryStream},
		{"A successful post-live exit while behind waits.", liveInput{event: captureEnded, status: model.LivePost, recorded: true, behind: true}, retryStream},
		{"Only a complete static pair seals on success.", liveInput{event: captureEnded, status: model.LivePost, recorded: true}, sealTracks},
		{"A replay with an incomplete track warns.", liveInput{event: siteAnswer, status: model.LiveWas, recorded: true, behind: true}, sealPartial},
		{"A replay with complete tracks seals.", liveInput{event: siteAnswer, status: model.LiveWas, recorded: true}, sealTracks},
		{"A replay before capture has nothing to file.", liveInput{event: siteAnswer, status: model.LiveWas}, giveUp},
		{"An explicit not-live answer warns if behind.", liveInput{event: siteAnswer, status: model.LiveNone, recorded: true, behind: true}, sealPartial},
		{"An explicit not-live answer seals if caught up.", liveInput{event: siteAnswer, status: model.LiveNone, recorded: true}, sealTracks},
		{"An ended stream with no parts cannot be joined.", liveInput{event: siteAnswer, status: model.LiveNone}, giveUp},
		{"An upcoming stream waits for its start.", liveInput{event: siteAnswer, status: model.LiveUpcoming, recording: scheduled}, retryStream},
		{"Upcoming after capture is one odd answer.", liveInput{event: siteAnswer, status: model.LiveUpcoming, recorded: true}, retryStream},
		{"A scheduled stream waits for usable formats.", liveInput{event: siteAnswer, status: model.LiveNow, start: hour, recording: scheduled, failure: missing}, retryStream},
		{"A new stream waits for usable formats.", liveInput{event: siteAnswer, status: model.LiveNow, start: now.Add(-14 * time.Minute), failure: missing}, retryStream},
		{"An older unsupported stream needs a person.", liveInput{event: siteAnswer, status: model.LiveNow, start: hour, failure: missing}, askPerson},
		{"One odd answer after sleep earns no hour.", liveInput{event: siteAnswer, recorded: true, recording: model.Recording{OddCount: 5, LastOdd: hour}}, retryStream},
		{"Five answers are too few even after an hour.", liveInput{event: siteAnswer, recorded: true, recording: model.Recording{OddCount: 4, OddFor: time.Hour}}, retryStream},
		{"Six answers too close together still wait.", liveInput{event: siteAnswer, recorded: true, recording: model.Recording{OddCount: 5, OddFor: time.Minute}}, retryStream},
		{"Odd answers after an active hour warn when behind.", liveInput{event: siteAnswer, recorded: true, behind: true, recording: odd}, sealPartial},
		{"Odd answers after an active hour leave a complete recording whole.", liveInput{event: siteAnswer, recorded: true, recording: odd}, sealTracks},
		{"A restart between answers adds no time.", liveInput{event: siteAnswer, recorded: true, recording: odd, runningSince: now}, retryStream},
		{"A 503 cannot be the sixth odd answer.", liveInput{event: noAnswer, recorded: true, recording: odd, failure: network}, retryStream},
		{"A missing downloader does not count as an answer.", liveInput{event: noAnswer, recorded: true, recording: odd, failure: failed{class: model.ErrUnknown}}, retryStream},
		{"An extractor failure waits for an update.", liveInput{event: noAnswer, recorded: true, failure: failed{class: model.ErrExtractor}}, retryStream},
		{"A failed local read with parts retries before the limit.", liveInput{event: localFailure, recorded: true, recording: model.Recording{Until: now.Add(time.Minute)}}, retryStream},
		{"A failed local read at the limit needs a person even with parts.", liveInput{event: localFailure, recorded: true, recording: expired}, askPerson},
		{"An unreadable recording at the limit needs a person even if its size is unknown.", liveInput{event: localFailure, recording: expired}, askPerson},
		{"A day of permission errors without a known end needs a person.", liveInput{event: localFailure, recording: model.Recording{LocalSince: now.Add(-24 * time.Hour)}}, askPerson},
		{"A day of errors on a sealed recording needs a person.", liveInput{event: localFailure, recorded: true, recording: model.Recording{Finish: true, LocalSince: now.Add(-24 * time.Hour)}}, askPerson},
		{"An empty recording still retries just before a day of disk errors.", liveInput{event: localFailure, recording: model.Recording{LocalSince: now.Add(-24*time.Hour + time.Second)}}, retryStream},
		{"A disk error without footage retries.", liveInput{event: noAnswer, failure: failed{class: model.ErrUnknown}}, retryStream},
		{"A full disk without footage waits.", liveInput{event: noAnswer, failure: full}, retryStream},
		{"A full disk with footage always warns.", liveInput{event: captureEnded, recorded: true, failure: full}, sealPartial},
		{"A rate limit before capture waits.", liveInput{event: noAnswer, failure: limited}, retryStream},
		{"A rate limit during capture waits.", liveInput{event: captureEnded, recorded: true, failure: limited}, retryStream},
		{"Sign-in before capture needs help.", liveInput{event: noAnswer, failure: login}, askPerson},
		{"Members-only during capture needs help.", liveInput{event: captureEnded, recorded: true, failure: failed{class: model.ErrMembersOnly}}, askPerson},
		{"A single private answer before the start waits.", liveInput{event: siteAnswer, failure: private, recording: scheduled}, retryStream},
		{"Two private answers over an hour are too few.", liveInput{event: siteAnswer, failure: private, recording: model.Recording{GoneCount: 1, GoneSince: hour}}, retryStream},
		{"Three recent deletions are too soon.", liveInput{event: siteAnswer, failure: deleted, recording: model.Recording{GoneCount: 2, GoneSince: now.Add(-29 * time.Minute)}}, retryStream},
		{"A third cancellation after half an hour ends the job.", liveInput{event: siteAnswer, failure: cancelled, recording: model.Recording{GoneCount: 2, GoneSince: now.Add(-30 * time.Minute)}}, giveUp},
		{"Private with parts uses the longer odd-answer rule.", liveInput{event: siteAnswer, failure: private, recorded: true, recording: model.Recording{GoneCount: 2, GoneSince: hour}}, retryStream},
		{"The three-day cutoff does not delete parts.", liveInput{event: noAnswer, recorded: true, recording: overdue, failure: network}, retryStream},
	}
	for _, test := range tests {
		t.Run(test.sentence, func(t *testing.T) {
			in := test.in
			in.now = now
			got := defaultSchedule.decideLive(in)
			if got.action != test.want {
				t.Fatalf("got %s, want %s", got.action, test.want)
			}
			if got.action == retryStream && !got.verdict.RunAfter.After(now) {
				t.Fatal("no next try")
			}
			if in.event == noAnswer && got.recording.OddCount != in.recording.OddCount {
				t.Fatal("counted a missing answer")
			}
			if !in.recorded && in.event != stopLive {
				in.recording = overdue
				if p := defaultSchedule.decideLive(in); p.action != giveUp {
					t.Fatalf("after three days got %s", p.action)
				}
			}
		})
	}
}
