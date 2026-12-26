package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/zeayush/notification-system-go/internal/platform/ids"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
)

// Request body limits, applied per route group in routes (server.go).
const (
	maxBodyBytes         = 64 << 10
	maxTemplateBodyBytes = 256 << 10 // template versions carry whole email bodies
)

type middleware func(http.Handler) http.Handler

// chain wraps h so that mws[0] is the outermost layer.
func chain(h http.Handler, mws ...middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

type ctxKey int

const routeInfoKey ctxKey = 0

// routeInfo carries per-request facts that inner layers learn and outer layers
// report. r.Pattern is set by the mux on the request *it* receives; middleware
// that calls r.WithContext hands the mux a copy, so the outer layers' r.Pattern
// stays empty. The outermost layer therefore puts a *routeInfo in the context,
// and the route wrapper every handler goes through fills it in. Everything runs
// on the request's goroutine, so no locking is needed.
type routeInfo struct {
	requestID string
	pattern   string
	client    string
}

func infoFrom(ctx context.Context) *routeInfo {
	info, _ := ctx.Value(routeInfoKey).(*routeInfo)
	return info
}

// requestIDFrom returns the request's ID, or "" outside a request.
func requestIDFrom(ctx context.Context) string {
	if info := infoFrom(ctx); info != nil {
		return info.requestID
	}
	return ""
}

// route records the matched pattern ("GET /v1/users/{id}") for logs and metrics.
func route(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := infoFrom(r.Context()); info != nil {
			info.pattern = r.Pattern
		}
		h.ServeHTTP(w, r)
	})
}

// A caller-supplied request ID is reused only if it is short and plain, so
// nothing odd reaches logs or response headers.
var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// observe is the outermost layer: it assigns the request ID, and after the
// request it writes one access-log line and records the metrics. It never logs
// the query string: tracking tokens live there.
func observe(log *slog.Logger, m *metrics, gen ids.Gen) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			id := r.Header.Get("X-Request-ID")
			if !requestIDRe.MatchString(id) {
				id = gen.New().String()
			}
			w.Header().Set("X-Request-ID", id)

			info := &routeInfo{requestID: id}
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), routeInfoKey, info)))

			status := sw.statusCode()
			elapsed := time.Since(start)
			pattern := info.pattern
			if pattern == "" {
				pattern = "unmatched"
			}
			m.observeRequest(pattern, status, elapsed)
			log.LogAttrs(r.Context(), levelFor(status), "request",
				slog.String("method", r.Method),
				slog.String("route", pattern),
				slog.Int("status", status),
				slog.Int64("bytes", sw.bytes),
				slog.Duration("duration", elapsed),
				slog.String(logging.KeyRequestID, id),
				slog.String(logging.KeyClient, info.client),
			)
		})
	}
}

func levelFor(status int) slog.Level {
	if status >= http.StatusInternalServerError {
		return slog.LevelWarn // the error itself is logged at Error by errorWriter
	}
	return slog.LevelInfo
}

// recoverPanics turns a handler panic into a logged error, a metric and a 500,
// never a crashed process. http.ErrAbortHandler is re-raised: it is how a
// handler deliberately aborts a response.
func recoverPanics(log *slog.Logger, m *metrics, e *errorWriter) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { //nolint:contextcheck // logging a panic needs no context
				rec := recover()
				if rec == nil {
					return
				}
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}
				m.panics.Inc()
				log.Error("panic in handler",
					slog.String(logging.KeyRequestID, requestIDFrom(r.Context())),
					slog.String("panic", fmt.Sprint(rec)),
					slog.String("stack", string(debug.Stack())),
				)
				if sw, ok := w.(*statusWriter); ok && sw.wroteHeader {
					return // too late for an error response; the client sees a truncated body
				}
				e.write(w, r, errPanic)
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// bodyLimit caps the request body; decodeStrict turns the overflow into a 413.
func bodyLimit(n int64) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, n)
			next.ServeHTTP(w, r)
		})
	}
}

// timeout gives the request context a deadline. Not http.TimeoutHandler (A17),
// which buffers the whole response and hides the handler's own errors: the
// store and Redis already honour the context, and a deadline surfaces as 503.
func timeout(d time.Duration) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// statusWriter records the status code and body size. Unwrap lets
// http.ResponseController reach the underlying writer (Flush, deadlines).
type statusWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status, w.wroteHeader = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) statusCode() int {
	if !w.wroteHeader {
		return http.StatusOK // nothing written: net/http sends 200
	}
	return w.status
}
