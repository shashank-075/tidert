package sessionstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
)

// openJournal opens an existing journal to append to it. A process killed while writing, or a full disk, leaves a line
// cut in the middle: the line is mended first, or the next event would be glued to it and lost with it.
func openJournal(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if err := mendTail(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("mend %s: %w", path, err)
	}
	return f, nil
}

// mendTail makes the journal end with a whole line. A cut line was never confirmed to anyone, so it is removed; a line
// that only misses its line feed is whole, and a reader may have seen it, so it is ended.
func mendTail(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size == 0 {
		return nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	start, err := lastLineStart(f, size)
	if err != nil {
		return err
	}
	tail := make([]byte, size-start)
	if _, err := f.ReadAt(tail, start); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var ev Event
	if json.Unmarshal(tail, &ev) == nil {
		_, err := f.Write([]byte{'\n'})
		return err
	}
	slog.Warn("sessionstore: removed a line cut by a crash or a full disk; it was never confirmed",
		"path", f.Name(), "bytes", len(tail))
	return f.Truncate(start)
}

func lastLineStart(f *os.File, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for end := size; end > 0; {
		n := min(int64(len(buf)), end)
		if _, err := f.ReadAt(buf[:n], end-n); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return end - n + int64(i) + 1, nil
		}
		end -= n
	}
	return 0, nil
}

// eventPrefix starts every line: seq is the first field of Event and is always written.
var eventPrefix = []byte(`{"seq":`)

// gluedEvents reads a line where whole events follow a cut one, as servers wrote them before cut lines were mended. It
// returns nothing unless the line ends with a whole event newer than after.
func gluedEvents(line []byte, after uint64) []Event {
	var out []Event
	for {
		i := bytes.Index(line, eventPrefix)
		if i < 0 {
			return nil
		}
		line = line[i:]
		dec := json.NewDecoder(bytes.NewReader(line))
		var ev Event
		if dec.Decode(&ev) != nil || ev.Type == "" || ev.SessionID == "" || ev.Seq <= after {
			line = line[len(eventPrefix):]
			continue
		}
		out, after = append(out, ev), ev.Seq
		line = line[dec.InputOffset():]
		if len(bytes.TrimSpace(line)) == 0 {
			return out
		}
	}
}
