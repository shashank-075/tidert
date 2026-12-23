package bash

import (
	"fmt"
	"os"
	"sync"
)

// maxSpillBytes caps on-disk spillover per command so a runaway infinite loop
// (e.g. `yes`) can never exhaust disk space while still preserving complete
// logs for huge compiler, test, and benchmark runs.
const maxSpillBytes = 32 << 20

type spillover struct {
	enabled bool

	mu        sync.Mutex
	file      *os.File
	path      string
	written   int
	truncated bool
	failed    bool
}

func newSpillover(enabled bool) *spillover {
	return &spillover{enabled: enabled}
}

func (s *spillover) writeChunk(label string, initial, extra []byte) {
	if s == nil || !s.enabled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.truncated {
		return
	}
	if s.file == nil {
		f, err := os.CreateTemp("", "tide-bash-*.log")
		if err != nil {
			s.failed = true
			return
		}
		_ = f.Chmod(0o600)
		s.file = f
		s.path = f.Name()
	}
	writeBounded := func(p []byte) {
		if len(p) == 0 || s.truncated {
			return
		}
		rem := maxSpillBytes - s.written
		if rem <= 0 {
			s.truncated = true
			return
		}
		if len(p) > rem {
			_, _ = s.file.Write(p[:rem])
			_, _ = s.file.WriteString("\n[spillover log capped at 32 MiB]\n")
			s.written = maxSpillBytes
			s.truncated = true
			return
		}
		n, _ := s.file.Write(p)
		s.written += n
	}
	if len(initial) > 0 {
		if label != "" && s.written > 0 {
			writeBounded([]byte("\n--- " + label + " ---\n"))
		}
		writeBounded(initial)
	}
	writeBounded(extra)
}

func (s *spillover) close() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	return s.path
}

// boundedBuf retains up to `max` bytes split across the leading 25% (head) and
// the trailing 75% (tail ring buffer), so verbose compiler and test runs keep
// both the invocation header at the top and the failure summary at the bottom.
// When attached to a spillover, the full stream is lazily flushed to disk on
// the very first overflow (zero disk I/O when output fits within `max`).
type boundedBuf struct {
	mu      sync.Mutex
	max     int
	headMax int
	tailMax int

	head    []byte
	tail    []byte
	tailPos int
	tailLen int

	dropped int
	total   int

	spill      *spillover
	spillLabel string
	spilled    bool
}

func newBoundedBuf(max int) *boundedBuf {
	return newBoundedBufWithSpill(max, nil, "")
}

func newBoundedBufWithSpill(max int, spill *spillover, label string) *boundedBuf {
	if max <= 0 {
		max = 1 << 20
	}
	headMax := max / 4
	tailMax := max - headMax
	return &boundedBuf{
		max:        max,
		headMax:    headMax,
		tailMax:    tailMax,
		spill:      spill,
		spillLabel: label,
	}
}

func (b *boundedBuf) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	origLen := len(p)
	b.total += origLen

	willOverflow := b.dropped > 0 || (len(b.head)+b.tailLen+len(p) > b.max)
	if willOverflow && b.spill != nil {
		if !b.spilled {
			b.spilled = true
			existing := b.orderedBytesLocked()
			b.spill.writeChunk(b.spillLabel, existing, p)
		} else {
			b.spill.writeChunk(b.spillLabel, nil, p)
		}
	}

	if len(b.head) < b.headMax {
		need := b.headMax - len(b.head)
		if len(p) <= need {
			b.head = append(b.head, p...)
			return origLen, nil
		}
		b.head = append(b.head, p[:need]...)
		p = p[need:]
	}

	if b.tailMax <= 0 {
		b.dropped += len(p)
		return origLen, nil
	}
	if b.tail == nil {
		capHint := b.tailMax
		if capHint > 64<<10 {
			capHint = 64 << 10
		}
		if len(p) > capHint && len(p) <= b.tailMax {
			capHint = len(p)
		} else if len(p) > b.tailMax {
			capHint = b.tailMax
		}
		b.tail = make([]byte, 0, capHint)
	}

	// Fast path when incoming slice alone exceeds tailMax: every currently
	// buffered tail byte plus the excess prefix of p is dropped.
	if len(p) >= b.tailMax {
		b.dropped += b.tailLen + (len(p) - b.tailMax)
		if len(b.tail) < b.tailMax {
			b.tail = make([]byte, b.tailMax)
		}
		copy(b.tail, p[len(p)-b.tailMax:])
		b.tailPos = 0
		b.tailLen = b.tailMax
		return origLen, nil
	}

	// Append while tail slice has not yet reached full ring capacity.
	if b.tailLen < b.tailMax {
		room := b.tailMax - b.tailLen
		if len(p) <= room {
			b.tail = append(b.tail, p...)
			b.tailLen += len(p)
			return origLen, nil
		}
		b.tail = append(b.tail, p[:room]...)
		b.tailLen = b.tailMax
		b.tailPos = 0
		p = p[room:]
	}

	// Ring overwrite of oldest tail bytes.
	b.dropped += len(p)
	first := b.tailMax - b.tailPos
	if len(p) <= first {
		copy(b.tail[b.tailPos:], p)
		b.tailPos = (b.tailPos + len(p)) % b.tailMax
	} else {
		copy(b.tail[b.tailPos:], p[:first])
		rem := len(p) - first
		copy(b.tail[:rem], p[first:])
		b.tailPos = rem
	}
	return origLen, nil
}

func (b *boundedBuf) orderedTailLocked() []byte {
	if b.tailLen == 0 {
		return nil
	}
	if b.tailPos == 0 {
		out := make([]byte, b.tailLen)
		copy(out, b.tail[:b.tailLen])
		return out
	}
	out := make([]byte, b.tailMax)
	n := copy(out, b.tail[b.tailPos:])
	copy(out[n:], b.tail[:b.tailPos])
	return out
}

func (b *boundedBuf) orderedBytesLocked() []byte {
	tail := b.orderedTailLocked()
	out := make([]byte, 0, len(b.head)+len(tail))
	out = append(out, b.head...)
	out = append(out, tail...)
	return out
}

func (b *boundedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	tail := b.orderedTailLocked()
	if b.dropped > 0 {
		marker := fmt.Sprintf("\n[truncated %d bytes]\n", b.dropped)
		var out []byte
		out = make([]byte, 0, len(b.head)+len(marker)+len(tail))
		out = append(out, b.head...)
		out = append(out, marker...)
		out = append(out, tail...)
		return string(out)
	}
	if len(tail) == 0 {
		return string(b.head)
	}
	out := make([]byte, 0, len(b.head)+len(tail))
	out = append(out, b.head...)
	out = append(out, tail...)
	return string(out)
}

// TailString returns the most recent retained bytes without the truncation
// marker, used for live interactive prompt detection so old output never fools
// the prompt detector after overflow.
func (b *boundedBuf) TailString() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tailLen > 0 {
		return string(b.orderedTailLocked())
	}
	return string(b.head)
}

func (b *boundedBuf) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.head) + b.tailLen
}

// TotalBytes returns the monotonic count of bytes written since creation,
// continuing to advance even after the buffer reaches max capacity.
func (b *boundedBuf) TotalBytes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}
