package vertex

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/zapway/zapway/pkg/gwerr"
)

// Publishers served by this adapter. Model Garden publishers are out of scope.
const (
	publisherGoogle    = "google"
	publisherAnthropic = "anthropic"
)

// claudeVersion is the anthropic_version Vertex requires in a rawPredict body.
const claudeVersion = "vertex-2023-10-16"

func badRequest(code, format string, args ...any) *gwerr.Error {
	return gwerr.New(gwerr.KindBadRequest, 0, code, fmt.Sprintf(format, args...))
}

// route is the resolved upstream model: its publisher and escaped id.
type route struct {
	publisher string
	model     string // path-escaped
}

// resolveModel picks the publisher from the upstream model id. The adapter
// never parses slugs: req.Model is already the upstream id. An explicit
// google/ or anthropic/ prefix wins; otherwise claude-* is Anthropic and any
// other id is Google.
func resolveModel(id string) (route, error) {
	publisher := ""
	if pub, rest, ok := strings.Cut(id, "/"); ok {
		switch pub {
		case publisherGoogle, publisherAnthropic:
			publisher, id = pub, rest
		default:
			return route{}, badRequest("unsupported_publisher", "unsupported model publisher %q", pub)
		}
	}
	if id == "" || strings.ContainsAny(id, "/:?#") {
		return route{}, badRequest("invalid_model", "model id is empty or contains a reserved character")
	}
	if publisher == "" {
		publisher = publisherGoogle
		if strings.HasPrefix(id, "claude-") {
			publisher = publisherAnthropic
		}
	}
	return route{publisher: publisher, model: url.PathEscape(id)}, nil
}

// path returns the request path for op (generateContent, rawPredict, ...).
// Claude always uses v1; Gemini uses the configured api_version.
func (r route) path(s settings, op string) string {
	ver := s.APIVersion
	if r.publisher == publisherAnthropic {
		ver = "v1"
	}
	return "/" + ver + "/projects/" + s.ProjectID + "/locations/" + s.Region +
		"/publishers/" + r.publisher + "/models/" + r.model + ":" + op
}
