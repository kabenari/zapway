package azure

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/providers/openaicompat"
)

// maxRetryAfterMS keeps the Duration conversion far from overflow.
const maxRetryAfterMS = 365 * 24 * 3600 * 1000

// mapError is openaicompat.DefaultMapError plus Azure's millisecond retry
// headers, used when the reply carries no usable Retry-After.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	e := openaicompat.DefaultMapError(resp, body)
	if e == nil || e.RetryAfter > 0 || resp == nil {
		return e
	}
	for _, name := range []string{"retry-after-ms", "x-ms-retry-after-ms"} {
		v := strings.TrimSpace(resp.Header.Get(name))
		if v == "" {
			continue
		}
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil || ms <= 0 || ms > maxRetryAfterMS {
			continue
		}
		e.RetryAfter = time.Duration(ms) * time.Millisecond
		break
	}
	return e
}
