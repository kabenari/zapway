package canonical

// Surface identifies a client-facing API shape.
type Surface string

const (
	// SurfaceChatCompletions is /v1/chat/completions, the canonical shape.
	SurfaceChatCompletions Surface = "chat_completions"
	// SurfaceResponses is the OpenAI Responses API, /v1/responses.
	SurfaceResponses Surface = "responses"
	// SurfaceMessages is the Anthropic Messages API, /v1/messages.
	SurfaceMessages Surface = "messages"
	// SurfaceEmbeddings is POST /v1/embeddings.
	SurfaceEmbeddings Surface = "embeddings"
	// SurfaceSpeech is POST /v1/audio/speech.
	SurfaceSpeech Surface = "audio_speech"
	// SurfaceTranscriptions is POST /v1/audio/transcriptions.
	SurfaceTranscriptions Surface = "audio_transcriptions"
)
