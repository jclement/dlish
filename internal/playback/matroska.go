// Reading a Matroska file's index. ffmpeg's tools cannot print it, and finding the key frames without
// it means reading the whole file, which on a network share takes minutes.
package playback

import (
	"errors"
	"io"
	"math/bits"
	"slices"
	"time"
)

// Element IDs, from RFC 9559.
const (
	idEBML          = 0x1A45DFA3
	idSegment       = 0x18538067
	idSeekHead      = 0x114D9B74
	idSeek          = 0x4DBB
	idSeekID        = 0x53AB
	idSeekPosition  = 0x53AC
	idInfo          = 0x1549A966
	idTimestampUnit = 0x2AD7B1
	idTracks        = 0x1654AE6B
	idTrackEntry    = 0xAE
	idTrackNumber   = 0xD7
	idTrackType     = 0x83
	idCluster       = 0x1F43B675
	idCues          = 0x1C53BB6B
	idCuePoint      = 0xBB
	idCueTime       = 0xB3
	idCuePositions  = 0xB7
	idCueTrack      = 0xF7
)

const (
	trackVideo = 1
	// maxIndexBytes bounds the memory a hostile file can take. A day of video with a key frame each
	// second needs about 2 MB.
	maxIndexBytes = 16 << 20
	// maxElements bounds the walk over the top of the file, which stops at the first cluster anyway.
	maxElements = 1000
	// maxTime keeps arithmetic on times defined. It is far above any real video.
	maxTime = 1000 * time.Hour
)

var errNoIndex = errors.New("the file has no index of key frames")

// readKeyframes returns the times in a Matroska or WebM file's index where its first video track can
// start, in order. It reads the start of the file and the index, and nothing between.
func readKeyframes(file io.ReaderAt, size int64) ([]time.Duration, error) {
	top := ebml{file: file, end: size}
	head, err := top.next()
	if err != nil || head.id != idEBML {
		return nil, errNoIndex
	}
	top.at = head.end
	segment, err := top.next()
	if err != nil || segment.id != idSegment {
		return nil, errNoIndex
	}
	index := cueIndex{unit: 1_000_000, cuesAt: -1}
	if err := index.readTop(file, segment.start, min(segment.end, size)); err != nil {
		return nil, err
	}
	if index.cues == nil && index.cuesAt >= 0 {
		walk := ebml{file: file, at: index.cuesAt, end: size}
		cues, err := walk.next()
		if err != nil || cues.id != idCues {
			return nil, errNoIndex
		}
		if index.cues, err = cues.read(file); err != nil {
			return nil, err
		}
	}
	return index.times()
}

// cueIndex gathers what the index needs to be understood.
type cueIndex struct {
	unit   uint64 // nanoseconds in one tick
	video  uint64 // number of the first video track
	cuesAt int64  // where the index is, from the seek head; -1 if unknown
	cues   []byte
}

func (c *cueIndex) readTop(file io.ReaderAt, start, end int64) error {
	walk := ebml{file: file, at: start, end: end}
	for range maxElements {
		found, err := walk.next()
		if errors.Is(err, io.EOF) || err == nil && found.id == idCluster {
			return nil
		}
		if err != nil {
			return err
		}
		walk.at = found.end
		if !slices.Contains([]uint64{idSeekHead, idInfo, idTracks, idCues}, found.id) {
			continue
		}
		content, err := found.read(file)
		if err != nil {
			return err
		}
		switch found.id {
		case idSeekHead:
			c.readSeekHead(content, start)
		case idInfo:
			each(content, func(id uint64, value []byte) {
				if id == idTimestampUnit && number(value) > 0 {
					c.unit = number(value)
				}
			})
		case idTracks:
			c.readTracks(content)
		case idCues:
			c.cues = content
		}
	}
	return errNoIndex
}

func (c *cueIndex) readSeekHead(content []byte, segment int64) {
	each(content, func(id uint64, seek []byte) {
		if id != idSeek {
			return
		}
		var target, position uint64
		each(seek, func(id uint64, value []byte) {
			switch id {
			case idSeekID:
				target = number(value)
			case idSeekPosition:
				position = number(value)
			}
		})
		if target == idCues && position < 1<<60 {
			c.cuesAt = segment + int64(position)
		}
	})
}

func (c *cueIndex) readTracks(content []byte) {
	each(content, func(id uint64, track []byte) {
		if id != idTrackEntry || c.video != 0 {
			return
		}
		var trackNumber, kind uint64
		each(track, func(id uint64, value []byte) {
			switch id {
			case idTrackNumber:
				trackNumber = number(value)
			case idTrackType:
				kind = number(value)
			}
		})
		if kind == trackVideo {
			c.video = trackNumber
		}
	})
}

func (c *cueIndex) times() ([]time.Duration, error) {
	var times []time.Duration
	each(c.cues, func(id uint64, point []byte) {
		if id != idCuePoint {
			return
		}
		var ticks uint64
		isVideo := false
		each(point, func(id uint64, value []byte) {
			switch id {
			case idCueTime:
				ticks = number(value)
			case idCuePositions:
				each(value, func(id uint64, value []byte) {
					isVideo = isVideo || id == idCueTrack && number(value) == c.video
				})
			}
		})
		high, nanoseconds := bits.Mul64(ticks, c.unit)
		if isVideo && high == 0 && nanoseconds < uint64(maxTime) {
			times = append(times, time.Duration(nanoseconds))
		}
	})
	if c.video == 0 || len(times) == 0 {
		return nil, errNoIndex
	}
	slices.Sort(times)
	return slices.Compact(times), nil
}

// ---- EBML ----

// element is one element's place in the file.
type element struct {
	id         uint64
	start, end int64 // of its content
}

func (e element) read(file io.ReaderAt) ([]byte, error) {
	size := e.end - e.start
	if size > maxIndexBytes {
		return nil, errNoIndex
	}
	content := make([]byte, size)
	if _, err := file.ReadAt(content, e.start); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return content, nil
}

// ebml walks elements that lie side by side in a file.
type ebml struct {
	file    io.ReaderAt
	at, end int64
}

// next reads the element at the current place without moving past it. io.EOF is the end.
func (w *ebml) next() (element, error) {
	if w.at >= w.end {
		return element{}, io.EOF
	}
	var head [12]byte // the longest ID and size
	n, err := w.file.ReadAt(head[:min(int64(len(head)), w.end-w.at)], w.at)
	if err != nil && !errors.Is(err, io.EOF) {
		return element{}, err
	}
	id, size, length, ok := header(head[:n])
	if !ok {
		return element{}, errNoIndex
	}
	found := element{id: id, start: w.at + int64(length), end: w.end}
	if size != unknownSize && size < uint64(w.end-found.start) {
		found.end = found.start + int64(size)
	}
	return found, nil
}

const unknownSize = 1<<64 - 1

// header reads an element's ID and size. ok is false if they are cut off or not valid.
func header(data []byte) (id, size uint64, length int, ok bool) {
	idLength := varLength(data, 4)
	if idLength == 0 {
		return 0, 0, 0, false
	}
	id = number(data[:idLength])
	rest := data[idLength:]
	sizeLength := varLength(rest, 8)
	if sizeLength == 0 {
		return 0, 0, 0, false
	}
	mask := uint64(1)<<(7*sizeLength) - 1
	if size = number(rest[:sizeLength]) & mask; size == mask {
		size = unknownSize
	}
	return id, size, idLength + sizeLength, true
}

// varLength is how many bytes a variable-length number takes, or 0 if they are not all there.
func varLength(data []byte, longest int) int {
	if len(data) == 0 {
		return 0
	}
	length := bits.LeadingZeros8(data[0]) + 1
	if length > longest || length > len(data) {
		return 0
	}
	return length
}

func number(data []byte) uint64 {
	if len(data) > 8 {
		return 0
	}
	var value uint64
	for _, b := range data {
		value = value<<8 | uint64(b)
	}
	return value
}

// each calls visit for the elements in content, and stops at the first that is damaged.
func each(content []byte, visit func(id uint64, value []byte)) {
	for len(content) > 0 {
		id, size, length, ok := header(content)
		if !ok || size > uint64(len(content)-length) {
			return
		}
		end := length + int(size)
		visit(id, content[length:end])
		content = content[end:]
	}
}
