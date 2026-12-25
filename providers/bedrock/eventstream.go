package bedrock

import (
	"errors"
	"io"

	"github.com/aws/smithy-go/eventstream"

	"github.com/zapway/zapway/pkg/gwerr"
)

// Frame kinds, from the ":message-type" header.
const (
	frameEvent     = "event"
	frameException = "exception"
	frameError     = "error"
)

// frame is one decoded eventstream message.
type frame struct {
	kind    string // event, exception or error
	typ     string // event type, exception type or error code
	payload []byte
}

// frameReader decodes the binary eventstream framing of a Bedrock streaming
// reply. CRCs and header parsing belong to the SDK decoder, which also bounds
// the size of one message.
type frameReader struct {
	body io.ReadCloser
	dec  *eventstream.Decoder
}

func newFrameReader(body io.ReadCloser) *frameReader {
	return &frameReader{body: body, dec: eventstream.NewDecoder()}
}

// next returns the next frame, io.EOF at a clean end of stream, and a
// *gwerr.Error for a truncated or corrupt one.
func (f *frameReader) next() (frame, error) {
	msg, err := f.dec.Decode(f.body, nil)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return frame{}, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return frame{}, errTruncated()
		}
		var ce *eventstream.ChecksumError
		if errors.As(err, &ce) {
			return frame{}, gwerr.Wrap(gwerr.KindUpstream, errors.New("corrupt eventstream frame"))
		}
		return frame{}, gwerr.FromTransport(err)
	}
	fr := frame{kind: header(msg, ":message-type"), payload: msg.Payload}
	switch fr.kind {
	case frameException:
		fr.typ = header(msg, ":exception-type")
	case frameError:
		fr.typ = header(msg, ":error-code")
	default:
		fr.kind = frameEvent
		fr.typ = header(msg, ":event-type")
	}
	return fr, nil
}

func (f *frameReader) close() error { return f.body.Close() }

func header(m eventstream.Message, name string) string {
	if v := m.Headers.Get(name); v != nil {
		return v.String()
	}
	return ""
}

// errTruncated is the error for a stream that ended before it was complete.
func errTruncated() *gwerr.Error {
	return gwerr.New(gwerr.KindRetryable, 0, "stream_truncated", "upstream stream ended before completion")
}
