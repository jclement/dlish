package queue

import (
	"sync"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Stages of a download, in order.
const (
	StageDownload = "download"
	StageMerge    = "merge"
	StageFile     = "file"
	// StageSubtitles is a job that fetches only subtitles, which takes moments. It has no percentage.
	StageSubtitles = "subtitles"
)

// Progress is where one download is now.
type Progress struct {
	Elapsed        time.Duration // estimated playable recording, zero until both checkpoints are known
	LiveAge        time.Duration
	Stage          string
	Downloaded     int64
	Total          int64   // zero when unknown
	Percent        float64 // of the whole; never goes backwards
	BytesPerSecond float64
	ETA            time.Duration
}

// yt-dlp fetches the video and then the audio as separate files, each from 0 to 100%, and does not
// say beforehand how many there will be. So the first file is given most of the bar, and each later
// one the same share of what is left. That can never go backwards, whatever a site sends.
const (
	videoShare = 0.90
	audioShare = 0.99 // an audio download is one file
)

// meter turns yt-dlp's per-file updates into progress of the whole. It is safe for concurrent use.
type meter struct {
	mu       sync.Mutex
	share    float64 // of the remaining bar that the current file gets
	started  bool
	progress Progress

	file           string  // being fetched now
	base           float64 // bar filled by finished files
	doneBytes      int64   // in finished files
	doneTotal      int64
	current, total int64 // downloaded and total of this file
}

func (m *meter) begin(audioOnly bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.share, m.base, m.file = videoShare, 0, ""
	if audioOnly {
		m.share = audioShare
	}
	m.doneBytes, m.doneTotal, m.current, m.total = 0, 0, 0, 0
	m.started, m.progress = true, Progress{Stage: StageDownload}
}

// stage moves on to merging or filing.
func (m *meter) stage(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enter(name)
}

// enter needs mu.
func (m *meter) enter(name string) {
	m.started = true
	m.progress.Stage, m.progress.BytesPerSecond, m.progress.ETA = name, 0, 0
	if name == StageFile {
		m.progress.Percent = 100
	}
}

func (m *meter) update(update model.Progress) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if update.Stage != StageDownload {
		if m.file != "" { // yt-dlp also converts small things, such as subtitles, before it downloads
			m.enter(update.Stage)
		}
		return
	}
	if m.file != "" && update.File != m.file {
		m.base += (1 - m.base) * m.share
		m.doneBytes += m.current
		m.doneTotal += max(m.total, m.current)
		m.current, m.total = 0, 0
	}
	m.file = update.File
	m.current = max(m.current, update.Downloaded)
	m.total = update.Total
	fraction := 0.0
	if update.Total > 0 {
		fraction = min(1, float64(update.Downloaded)/float64(update.Total))
	}
	next := Progress{
		Stage: StageDownload, Downloaded: m.doneBytes + m.current,
		Percent:        max(m.progress.Percent, 100*(m.base+(1-m.base)*m.share*fraction)),
		BytesPerSecond: update.Speed, ETA: update.ETA,
	}
	if update.Total > 0 {
		next.Total = m.doneTotal + max(update.Total, m.current)
	}
	m.progress = next
}

func (m *meter) read() (Progress, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.progress, m.started
}
