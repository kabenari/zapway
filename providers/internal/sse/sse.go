// Package sse reads server-sent event frames. It is shared by the native
// provider adapters under providers/ and is stdlib-only. Go's internal rule
// keeps it out of the public plugin contract.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// ErrFrameTooLarge is returned when a line or frame exceeds the size limit.
var ErrFrameTooLarge = errors.New("sse: frame exceeds the size limit")

// Frame is one server-sent event.
type Frame struct {
	Event string // value of the "event:" field, "" when absent
	Data  []byte // "data:" lines joined by "\n"
}

// Reader reads frames from an SSE body. It is single-consumer.
type Reader struct {
	r   *bufio.Reader
	max int
}

// NewReader returns a Reader that fails with ErrFrameTooLarge once a line or a
// frame's joined data exceeds maxFrame bytes.
func NewReader(r io.Reader, maxFrame int) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 64<<10), max: maxFrame}
}

func (r *Reader) readLine() ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > r.max {
			return nil, ErrFrameTooLarge
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if len(line) > 0 && errors.Is(err, io.EOF) {
				return bytes.TrimRight(line, "\r\n"), nil
			}
			return nil, err
		}
		return bytes.TrimRight(line, "\r\n"), nil
	}
}

// Next returns the next frame. It skips comment lines and the id and retry
// fields, and accepts LF and CRLF. A frame cut short by EOF is returned first,
// then io.EOF.
func (r *Reader) Next() (Frame, error) {
	var f Frame
	have, haveData := false, false
	for {
		line, err := r.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) && have {
				return f, nil
			}
			return Frame{}, err
		}
		if len(line) == 0 {
			if have {
				return f, nil
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		name, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(name) {
		case "event":
			f.Event = string(value)
			have = true
		case "data":
			if haveData {
				f.Data = append(f.Data, '\n')
			}
			f.Data = append(f.Data, value...)
			haveData, have = true, true
			if len(f.Data) > r.max {
				return Frame{}, ErrFrameTooLarge
			}
		}
	}
}
