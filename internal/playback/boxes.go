// Cutting a fragmented MP4 stream apart. ffmpeg writes one continuous stream, and a browser wants its
// header once and then pieces that each cover a known time.
package playback

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// maxBox bounds what is held in memory at once. A key frame every 10 s of 4K at 60 Mbit/s is 75 MB, but
// only headers and converted pieces, which are far smaller, are ever held.
const maxBox = 64 << 20

// boxReader reads the top level of an MP4 stream.
type boxReader struct {
	from *bufio.Reader
	// timescales are the ticks per second of each track, from the header.
	timescales map[uint32]uint32
}

func newBoxReader(from io.Reader) *boxReader {
	return &boxReader{from: bufio.NewReaderSize(from, 1<<16), timescales: map[uint32]uint32{}}
}

// peek returns the kind and full size of the next box.
func (b *boxReader) peek() (kind string, size int64, err error) {
	head, err := b.from.Peek(8)
	if err != nil {
		if len(head) == 0 && errors.Is(err, io.EOF) {
			return "", 0, io.EOF
		}
		return "", 0, fmt.Errorf("reading ffmpeg's output: %w", io.ErrUnexpectedEOF)
	}
	size = int64(binary.BigEndian.Uint32(head))
	if size == 1 { // a 64-bit size follows
		if head, err = b.from.Peek(16); err != nil {
			return "", 0, fmt.Errorf("reading ffmpeg's output: %w", io.ErrUnexpectedEOF)
		}
		size = int64(binary.BigEndian.Uint64(head[8:]))
	}
	if size < 8 {
		return "", 0, errors.New("ffmpeg's output is not MP4")
	}
	return string(head[4:8]), size, nil
}

func (b *boxReader) read(size int64) ([]byte, error) {
	if size > maxBox {
		return nil, errors.New("ffmpeg's output has a part that is too large")
	}
	box := make([]byte, size)
	if _, err := io.ReadFull(b.from, box); err != nil {
		return nil, fmt.Errorf("reading ffmpeg's output: %w", err)
	}
	return box, nil
}

// header reads everything before the first fragment.
func (b *boxReader) header() ([]byte, error) {
	var header []byte
	for {
		kind, size, err := b.peek()
		if errors.Is(err, io.EOF) && len(header) > 0 {
			return header, nil // nothing follows: the piece is empty
		}
		if err != nil {
			return nil, err
		}
		if kind == "moof" {
			return header, nil
		}
		box, err := b.read(size)
		if err != nil {
			return nil, err
		}
		if kind == "moov" {
			b.readTimescales(box)
		}
		if kind == "ftyp" || kind == "moov" {
			header = append(header, box...)
		}
	}
}

// fragment reads one moof and its mdat. start is the time of its first track. io.EOF is the end.
func (b *boxReader) fragment() (content []byte, start time.Duration, err error) {
	for {
		kind, size, err := b.peek()
		if err != nil {
			return nil, 0, err
		}
		box, err := b.read(size)
		if err != nil {
			return nil, 0, err
		}
		switch kind {
		case "moof":
			content, start = box, b.startOf(box)
		case "mdat":
			if content != nil {
				return append(content, box...), start, nil
			}
		}
	}
}

func (b *boxReader) readTimescales(moov []byte) {
	eachBox(moov[8:], func(kind string, track []byte) {
		if kind != "trak" {
			return
		}
		var id, timescale uint32
		eachBox(track, func(kind string, content []byte) {
			switch kind {
			case "tkhd":
				id = field(content, 12, 20)
			case "mdia":
				eachBox(content, func(kind string, content []byte) {
					if kind == "mdhd" {
						timescale = field(content, 12, 20)
					}
				})
			}
		})
		b.timescales[id] = timescale
	})
}

// field reads a 32-bit number whose place depends on the version of its box.
func field(content []byte, short, long int) uint32 {
	at := short
	if len(content) > 0 && content[0] == 1 {
		at = long
	}
	if len(content) < at+4 {
		return 0
	}
	return binary.BigEndian.Uint32(content[at:])
}

func (b *boxReader) startOf(moof []byte) (start time.Duration) {
	found := false
	eachBox(moof[8:], func(kind string, content []byte) {
		if kind != "traf" || found {
			return
		}
		found = true
		var track uint32
		var ticks uint64
		eachBox(content, func(kind string, content []byte) {
			switch {
			case kind == "tfhd" && len(content) >= 8:
				track = binary.BigEndian.Uint32(content[4:])
			case kind == "tfdt" && len(content) >= 12 && content[0] == 1:
				ticks = binary.BigEndian.Uint64(content[4:])
			case kind == "tfdt" && len(content) >= 8:
				ticks = uint64(binary.BigEndian.Uint32(content[4:]))
			}
		})
		if timescale := b.timescales[track]; timescale > 0 {
			start = time.Duration(float64(ticks) / float64(timescale) * float64(time.Second))
		}
	})
	return start
}

func eachBox(content []byte, visit func(kind string, content []byte)) {
	for len(content) >= 8 {
		size := int64(binary.BigEndian.Uint32(content))
		if size < 8 || size > int64(len(content)) {
			return
		}
		visit(string(content[4:8]), content[8:size])
		content = content[size:]
	}
}
