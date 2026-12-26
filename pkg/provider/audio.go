package provider

import (
	"context"

	"github.com/zapway/zapway/internal/canonical"
)

// Aliases of the canonical audio types, so out-of-tree plugins can name them.
type (
	SpeechRequest         = canonical.SpeechRequest
	SpeechResponse        = canonical.SpeechResponse
	TranscriptionRequest  = canonical.TranscriptionRequest
	TranscriptionResponse = canonical.TranscriptionResponse
)

// Speaker is implemented by providers that turn text into speech, declared by
// the manifest capability "speech".
type Speaker interface {
	// Speech sends one request and returns once the provider has accepted it,
	// with the audio still to be read. Every failure knowable from the status
	// and headers is returned here, so the host can still fall back. It must
	// not mutate req.
	Speech(ctx context.Context, req *canonical.SpeechRequest) (*canonical.SpeechResponse, error)
}

// Transcriber is implemented by providers that turn speech into text, declared
// by the manifest capability "transcription".
type Transcriber interface {
	// Transcribe sends one request. A field or format the provider cannot
	// honour is a gwerr.KindBadRequest error, never dropped. It must not
	// mutate req.
	Transcribe(ctx context.Context, req *canonical.TranscriptionRequest) (*canonical.TranscriptionResponse, error)
}
