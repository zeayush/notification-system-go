package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// DemoConfig is what the demo page and its service worker need, served as
// /demo/config.js. Every value in it is public: a Firebase web config is
// meant to ship to browsers, and the API key holds only the demo scope.
type DemoConfig struct {
	Firebase   FirebaseWebConfig `json:"firebase"`
	VAPIDKey   string            `json:"vapidKey"`
	APIKey     string            `json:"apiKey"` // a demo-scoped key
	UserPrefix string            `json:"userPrefix"`
}

// FirebaseWebConfig is the web app config from the Firebase console, with
// the field names the Firebase JS SDK expects.
type FirebaseWebConfig struct {
	APIKey            string `json:"apiKey"`
	ProjectID         string `json:"projectId"`
	MessagingSenderID string `json:"messagingSenderId"`
	AppID             string `json:"appId"`
}

// demoCSP allows the Firebase SDK (gstatic) and its token calls
// (*.googleapis.com), and nothing else that isn't ours.
const demoCSP = "default-src 'self'; script-src 'self' https://www.gstatic.com; " +
	"connect-src 'self' https://*.googleapis.com; img-src 'self' data:; " +
	"style-src 'self' 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Demo serves the web push demo (PLAN §24.6): a page that asks for
// notification permission, registers its FCM token for a demo_ user and
// posts push receipts back. Everything lives under /demo/, so the service
// worker's scope is /demo/ and nothing is registered at the site root.
type Demo struct {
	files map[string]demoFile // by route path
}

type demoFile struct {
	body        []byte
	contentType string
}

// NewDemo reads the page's files from files (index.html, app.js, sw.js) and
// renders cfg into config.js. A missing file is an error: it is a build bug,
// better found at startup than by the first visitor.
func NewDemo(files fs.FS, cfg DemoConfig) (*Demo, error) {
	const js = "text/javascript; charset=utf-8"
	d := &Demo{files: map[string]demoFile{}}
	for path, f := range map[string]struct{ name, ctype string }{
		"/demo/":       {"index.html", "text/html; charset=utf-8"},
		"/demo/app.js": {"app.js", js},
		"/demo/sw.js":  {"sw.js", js},
	} {
		b, err := fs.ReadFile(files, f.name)
		if err != nil {
			return nil, fmt.Errorf("demo: %w", err)
		}
		d.files[path] = demoFile{body: b, contentType: f.ctype}
	}
	// encoding/json escapes <, >, &, U+2028 and U+2029, so the object is
	// safe to embed in a script.
	b, err := json.Marshal(cfg) //nolint:gosec // the demo-scope key is public by design: it ships in the page
	if err != nil {
		return nil, fmt.Errorf("demo config: %w", err)
	}
	d.files["/demo/config.js"] = demoFile{
		body:        []byte("self.NOTIFY_DEMO = " + string(b) + ";\n"),
		contentType: js,
	}
	return d, nil
}

func (d *Demo) register(mux *http.ServeMux, public func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /demo", public(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/demo/", http.StatusMovedPermanently)
	}))
	for path := range d.files {
		pattern := "GET " + path
		if strings.HasSuffix(path, "/") {
			pattern += "{$}" // the page itself, not everything under /demo/
		}
		mux.Handle(pattern, public(d.serve))
	}
}

func (d *Demo) serve(w http.ResponseWriter, r *http.Request) {
	f, ok := d.files[r.URL.Path]
	if !ok { // unreachable: every pattern is a key
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", f.contentType)
	h.Set("Content-Security-Policy", demoCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(f.body)
}

// demoMayRegister refuses a demo-scoped key a user outside DemoUserPrefix.
// Its key ships in a public page; without this anyone could attach their own
// browser to a real user and receive that user's notifications.
func demoMayRegister(ctx context.Context, userID string) error {
	c, err := clientFrom(ctx)
	if err != nil {
		return err
	}
	if c.HasScope(domain.ScopeSend) || strings.HasPrefix(userID, domain.DemoUserPrefix) {
		return nil
	}
	return domain.ErrForbidden
}
