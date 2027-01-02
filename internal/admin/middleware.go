package admin

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/store"
)

const (
	headerTraceID = "x-gw-trace-id"
	cookieName    = "zw_session"
)

type ctxKey int

const (
	ctxTrace ctxKey = iota
	ctxPrincipal
	ctxAudit
)

// principal is the authenticated admin user of a request.
type principal struct {
	User      store.User
	Token     string // the session token presented
	ViaCookie bool
}

func traceIDFrom(ctx context.Context) string {
	s, _ := ctx.Value(ctxTrace).(string)
	return s
}

func principalFrom(ctx context.Context) principal {
	p, _ := ctx.Value(ctxPrincipal).(principal)
	return p
}

// statusWriter records the response status for the request log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// chain wraps the API mux: trace id, no-store, request log, panic recovery.
// Request logs carry the method, path and status only: never headers, query
// strings or bodies.
func (a *api) chain(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace := rand.Text()
		w.Header().Set(headerTraceID, trace)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r = r.WithContext(context.WithValue(r.Context(), ctxTrace, trace))
		sw := &statusWriter{ResponseWriter: w}
		start := a.now()
		defer func() {
			if rec := recover(); rec != nil {
				a.log.Error("admin handler panic", "trace_id", trace, "panic", rec, "stack", string(debug.Stack()))
				if sw.status == 0 {
					writeError(sw, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error"})
				}
			}
			a.log.Info("admin request", "trace_id", trace, "method", r.Method, "path", r.URL.Path,
				"status", sw.status, "duration_ms", a.now().Sub(start).Milliseconds())
		}()
		next.ServeHTTP(sw, r)
	})
}

// singleAuthorization refuses a request with several Authorization headers: a
// proxy and the gateway could disagree on which one counts.
func singleAuthorization(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) > 1 {
			writeError(w, badRequest("only one Authorization header is allowed"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handlerFunc is an endpoint that reports failure by returning an error.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

// serve adapts a handlerFunc: a returned error becomes a JSON error response,
// and server-side causes are logged with the trace id.
func (a *api) serve(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			ae := asAPIError(err)
			if ae.Status >= 500 {
				a.log.Error("admin request failed", "trace_id", traceIDFrom(r.Context()), "error", ae.Err)
			}
			writeError(w, ae)
		}
	})
}

// authenticate requires a live session of an existing, enabled user whose role
// the route allows. Only "Bearer zws_..." and the session cookie are accepted: a
// virtual key ("gw-...") or anything else is the same 401 as no credentials.
// The user, org and role come from the session and the store, never from a
// request header.
func (a *api) authenticate(level access, unenrolled bool, next http.Handler) http.Handler {
	return a.serve(func(w http.ResponseWriter, r *http.Request) error {
		token, viaCookie := tokenFrom(r)
		if token == "" {
			return unauthorized()
		}
		sess, ok := a.sessions.Lookup(token)
		if !ok {
			return unauthorized()
		}
		u, err := a.st.GetUser(r.Context(), sess.UserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				a.sessions.RevokeUser(sess.UserID)
				return unauthorized()
			}
			return mapStoreError(opRead, err)
		}
		if u.Disabled || u.OrgID != sess.OrgID {
			a.sessions.RevokeUser(u.ID)
			return unauthorized()
		}
		sec, err := a.st.GetUserSecurity(r.Context(), u.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		if sessionEnded(sec, sess.CreatedAt) {
			a.sessions.Revoke(token)
			return unauthorized()
		}
		if !level.allows(u.Role) {
			return forbidden("your role does not allow this operation")
		}
		if viaCookie && !safeMethod(r.Method) && !sameOrigin(r) {
			return forbidden("cross-origin request rejected")
		}
		if !unenrolled {
			required, err := a.twoStepRequired(r.Context(), u, sec)
			if err != nil {
				return err
			}
			if required {
				return apiError{Status: http.StatusForbidden, Code: codeTwoStepRequired, Message: "set up two-step login to continue"}
			}
		}
		ctx := context.WithValue(r.Context(), ctxPrincipal, principal{User: u, Token: token, ViaCookie: viaCookie})
		next.ServeHTTP(w, r.WithContext(ctx))
		return nil
	})
}

// tokenFrom extracts a session token. When an Authorization header is present
// it alone is considered, so a stray cookie cannot rescue a bad bearer value.
func tokenFrom(r *http.Request) (token string, viaCookie bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, val, ok := strings.Cut(h, " ")
		val = strings.TrimSpace(val)
		if !ok || !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(val, auth.TokenPrefix) {
			return "", false
		}
		return val, false
	}
	if c, err := r.Cookie(cookieName); err == nil && strings.HasPrefix(c.Value, auth.TokenPrefix) {
		return c.Value, true
	}
	return "", false
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// sameOrigin allows a missing Origin and rejects one whose host differs from
// the request host.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && u.Host == r.Host
}
