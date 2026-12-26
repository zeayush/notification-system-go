package httpapi

import (
	"bytes"
	"context"
	"errors"
	htmltemplate "html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/logging"
	"github.com/zeayush/notification-system-go/internal/receipts"
	"github.com/zeayush/notification-system-go/internal/tracking"
)

// The public tracking endpoints (PLAN §14). They are unauthenticated: the
// signed token in the URL is the credential.
const (
	// recordTimeout bounds recording an open, click or unsubscribe. The
	// context is detached from the request's: mail scanners and impatient
	// readers close the connection early, and the record should still land.
	recordTimeout = 2 * time.Second
	// maxTrackingBodyBytes: RFC 8058's body is "List-Unsubscribe=One-Click"
	// and a push receipt is a token and a word.
	maxTrackingBodyBytes = 1 << 10
)

// tracker serves the tracking routes.
type tracker struct {
	signer   *tracking.Signer
	receipts Receipts
	log      *slog.Logger
	m        *metrics
	errs     *errorWriter // JSON errors, for POST /v1/receipts/push
}

// openPixel serves GET /t/o/{file}. It always answers 200 with the GIF, for
// a bad token or a failed record too: a broken image in the reader's mail is
// worse than a lost open, and the response must not tell a prober anything.
func (t *tracker) openPixel(w http.ResponseWriter, r *http.Request) {
	if token, ok := strings.CutSuffix(r.PathValue("file"), ".gif"); ok {
		if id, err := t.signer.Verify(tracking.PurposeOpen, token); err == nil {
			_ = t.record(r, "open", func(ctx context.Context) error {
				return t.receipts.Opened(ctx, id, requestMeta(r))
			})
		}
	}
	h := w.Header()
	h.Set("Content-Type", "image/gif")
	h.Set("Content-Length", strconv.Itoa(len(tracking.GIF)))
	noStore(h)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(tracking.GIF)
}

// click serves GET /t/c/{token}?u={target}&s={sig}. The token names the
// delivery; s signs (delivery, target), so the link can't be turned into an
// open redirect. Any failure is a 400 with no Location.
//
// The click is recorded before the redirect, bounded by recordTimeout; a
// failed record is logged and counted, and the reader is redirected anyway.
func (t *tracker) click(w http.ResponseWriter, r *http.Request) {
	id, err := t.signer.Verify(tracking.PurposeClick, r.PathValue("token"))
	q := r.URL.Query()
	target := q.Get("u")
	if err != nil || !t.signer.VerifyLink(id, target, q.Get("s")) || !redirectable(target) {
		plainError(w, http.StatusBadRequest, "This link is invalid or has been altered.")
		return
	}
	_ = t.record(r, "click", func(ctx context.Context) error {
		return t.receipts.Clicked(ctx, id, target, requestMeta(r))
	})
	h := w.Header()
	noStore(h)
	h.Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // target is covered by the signature checked above
}

// unsubscribePage serves GET /u/{token}: a confirmation page only. It never
// unsubscribes: mail security scanners fetch every link in a message, and a
// GET that unsubscribed would unsubscribe every recipient behind one.
func (t *tracker) unsubscribePage(w http.ResponseWriter, r *http.Request) {
	if _, err := t.signer.Verify(tracking.PurposeUnsubscribe, r.PathValue("token")); err != nil {
		writePage(w, http.StatusBadRequest, page{Title: "Invalid link", Message: "This unsubscribe link is invalid or has been altered."})
		return
	}
	writePage(w, http.StatusOK, page{
		Title:   "Unsubscribe",
		Message: "Stop receiving emails like this one?",
		Form:    true,
	})
}

// unsubscribe serves POST /u/{token}: RFC 8058 one-click unsubscribe from a
// mail client (body "List-Unsubscribe=One-Click") or the confirmation form.
// The body carries nothing we need, so it isn't parsed: the signed token is
// the whole request.
func (t *tracker) unsubscribe(w http.ResponseWriter, r *http.Request) {
	id, err := t.signer.Verify(tracking.PurposeUnsubscribe, r.PathValue("token"))
	if err != nil {
		writePage(w, http.StatusBadRequest, page{Title: "Invalid link", Message: "This unsubscribe link is invalid or has been altered."})
		return
	}
	err = t.record(r, "unsubscribe", func(ctx context.Context) error {
		return t.receipts.Unsubscribed(ctx, id, requestMeta(r))
	})
	var verr *domain.ValidationError
	switch {
	case err == nil:
		writePage(w, http.StatusOK, page{Title: "You're unsubscribed", Message: "You won't receive emails like this one any more."})
	case errors.As(err, &verr):
		writePage(w, http.StatusBadRequest, page{
			Title:   "Can't unsubscribe",
			Message: "These emails are about your account's security and can't be turned off.",
		})
	default:
		w.Header().Set("Retry-After", "60")
		writePage(w, http.StatusServiceUnavailable, page{Title: "Please try again", Message: "We couldn't process your request. Please try again in a minute."})
	}
}

// record runs fn with a context detached from the request's and bounded by
// recordTimeout. A failure (other than a refused unsubscribe, which is an
// answer, not a failure) is logged and counted here, so callers that don't
// need the error can drop it.
func (t *tracker) record(r *http.Request, kind string, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), recordTimeout)
	defer cancel()
	err := fn(ctx)
	var verr *domain.ValidationError
	if err != nil && !errors.As(err, &verr) {
		t.m.trackingErrors.WithLabelValues(kind).Inc()
		t.log.WarnContext(r.Context(), "tracking record failed",
			slog.String("kind", kind),
			slog.String(logging.KeyRequestID, requestIDFrom(r.Context())),
			logging.Err(err))
	}
	return err
}

// redirectable reports whether a click may redirect to target: an absolute
// http(s) URL with a host. The signature already proves we wrote the link;
// this is defence in depth against a template that produced javascript: or
// data: links.
func redirectable(target string) bool {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// requestMeta is what the request tells us about the reader. The IP is the
// TCP peer's: X-Forwarded-For is spoofable and these routes are
// unauthenticated. Behind a proxy every reader has the proxy's network,
// which only weakens analytics. receipts truncates it before storing.
func requestMeta(r *http.Request) receipts.Meta {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	return receipts.Meta{UserAgent: r.UserAgent(), IP: ip}
}

func noStore(h http.Header) {
	h.Set("Cache-Control", "no-store, max-age=0")
}

func plainError(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	noStore(h)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg + "\n"))
}

// page is the data for pageTmpl.
type page struct {
	Title   string
	Message string
	Form    bool // show the confirm button
}

// pageTmpl is the one page the tracking routes show. The form has no action:
// it posts to the page's own URL, token included.
var pageTmpl = htmltemplate.Must(htmltemplate.New("page").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>
body { font: 16px/1.5 system-ui, sans-serif; max-width: 32rem; margin: 4rem auto; padding: 0 1rem; color: #1f2328; }
button { font: inherit; padding: .5rem 1.25rem; cursor: pointer; }
</style>
</head>
<body>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
{{- if .Form}}
<form method="post">
<input type="hidden" name="List-Unsubscribe" value="One-Click">
<button type="submit">Unsubscribe</button>
</form>
{{- end}}
</body>
</html>
`))

func writePage(w http.ResponseWriter, status int, p page) {
	var buf bytes.Buffer
	if err := pageTmpl.Execute(&buf, p); err != nil {
		// The template and its data are ours; this is a programming error.
		plainError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	noStore(h)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
