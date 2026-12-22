package tracking

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

// Links builds the public tracking URLs that internal/httpapi/tracking.go
// serves. Email and push builders share it, so the URL shapes live in one
// place.
type Links struct {
	signer    *Signer
	publicURL string // no trailing slash
}

// NewLinks returns Links rooted at publicURL (PUBLIC_URL), which must be an
// absolute http(s) URL.
func NewLinks(s *Signer, publicURL string) (Links, error) {
	if s == nil {
		return Links{}, errors.New("tracking links: nil signer")
	}
	u, err := url.Parse(publicURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Links{}, fmt.Errorf("tracking links: PUBLIC_URL must be an absolute http(s) URL, got %q", publicURL)
	}
	return Links{signer: s, publicURL: strings.TrimRight(publicURL, "/")}, nil
}

// Signer returns the signer the links are signed with.
func (l Links) Signer() *Signer { return l.signer }

// Open is the open pixel: {PUBLIC_URL}/t/o/{token}.gif.
func (l Links) Open(id uuid.UUID) string {
	return l.publicURL + "/t/o/" + l.signer.Token(PurposeOpen, id) + ".gif"
}

// Click is a tracked link to target: {PUBLIC_URL}/t/c/{token}?s={sig}&u={target}.
// The token names the delivery; s signs (delivery, target), so the link
// can't be turned into an open redirect.
func (l Links) Click(id uuid.UUID, target string) string {
	q := url.Values{"u": {target}, "s": {l.signer.LinkSig(id, target)}}
	return l.publicURL + "/t/c/" + l.signer.Token(PurposeClick, id) + "?" + q.Encode()
}

// Unsubscribe is the one-click unsubscribe URL: {PUBLIC_URL}/u/{token}.
func (l Links) Unsubscribe(id uuid.UUID) string {
	return l.publicURL + "/u/" + l.signer.Token(PurposeUnsubscribe, id)
}
