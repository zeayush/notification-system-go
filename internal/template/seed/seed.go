// Package seed holds the hotel's notification templates and installs them
// through the template admin, so they pass exactly the validation an operator's
// templates do (A21).
//
// Each template is hotel/<key>.json, plus hotel/<key>.email.html for the email
// HTML. The JSON's "example" is a payload in the shape the hotel sends: it
// documents the data contract, and the tests preview every channel with it.
//
// Conventions the templates follow: dates are YYYY-MM-DD (check_in) and print
// as-is; instants are RFC 3339 (hold_expires_at) and print in the user's
// timezone; money is integer paise, shown with "Rs. " in SMS to stay GSM-7; an
// optional amount (refund_amount_paise) is omitted, not zero, when there is
// none, because a template can't tell a JSON 0 from a present value.
package seed

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/template"
)

// Hotel is the hotel's ten templates; Load(HotelFS()) reads them.
//
//go:embed hotel/*.json hotel/*.html
var Hotel embed.FS

// HotelFS returns Hotel rooted at its hotel directory.
func HotelFS() fs.FS {
	sub, err := fs.Sub(Hotel, "hotel")
	if err != nil {
		panic(err) // "hotel" is a valid path; fs.Sub fails only on invalid ones
	}
	return sub
}

// File is one template: its key, category, default channels and the sources of
// the version to publish.
type File struct {
	Key             string
	Category        string
	DefaultChannels []domain.Channel
	Example         map[string]any
	Sources         []domain.TemplateSource
}

type fileJSON struct {
	Key             string           `json:"key"`
	Category        string           `json:"category"`
	DefaultChannels []domain.Channel `json:"default_channels"`
	Example         map[string]any   `json:"example"`
	Sources         []sourceJSON     `json:"sources"`
}

type sourceJSON struct {
	Channel        domain.Channel               `json:"channel"`
	Locale         string                       `json:"locale"`
	Subject        string                       `json:"subject"`
	BodyText       string                       `json:"body_text"`
	BodyHTMLFile   string                       `json:"body_html_file"` // a sibling file
	PushTitle      string                       `json:"push_title"`
	Link           string                       `json:"link"`
	ProviderParams map[string]map[string]string `json:"provider_params"`
	RequiredVars   []string                     `json:"required_vars"`
	OptionalVars   []string                     `json:"optional_vars"`
}

// Load reads every *.json file at the root of fsys, in name order. It checks
// the files' structure only; the template admin validates the templates.
func Load(fsys fs.FS) ([]File, error) {
	names, err := fs.Glob(fsys, "*.json")
	if err != nil {
		return nil, fmt.Errorf("list seed files: %w", err)
	}
	if len(names) == 0 {
		return nil, errors.New("no seed files")
	}
	files := make([]File, 0, len(names))
	for _, name := range names {
		f, err := loadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("seed file %s: %w", name, err)
		}
		files = append(files, f)
	}
	return files, nil
}

func loadFile(fsys fs.FS, name string) (File, error) {
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return File{}, fmt.Errorf("read: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelled field would silently drop a template field
	dec.UseNumber()             // the example must decode as a request body does
	var fj fileJSON
	if err := dec.Decode(&fj); err != nil {
		return File{}, fmt.Errorf("decode: %w", err)
	}
	if want := strings.TrimSuffix(name, ".json"); fj.Key != want {
		return File{}, fmt.Errorf("key %q doesn't match the file name (want %q)", fj.Key, want)
	}

	f := File{Key: fj.Key, Category: fj.Category, DefaultChannels: fj.DefaultChannels, Example: fj.Example}
	for i, s := range fj.Sources {
		src := domain.TemplateSource{
			TemplateRef:    domain.TemplateRef{Template: fj.Key, Channel: s.Channel, Locale: s.Locale},
			Subject:        s.Subject,
			BodyText:       s.BodyText,
			PushTitle:      s.PushTitle,
			Link:           s.Link,
			ProviderParams: s.ProviderParams,
			RequiredVars:   s.RequiredVars,
			OptionalVars:   s.OptionalVars,
		}
		if s.BodyHTMLFile != "" {
			html, err := fs.ReadFile(fsys, path.Clean(s.BodyHTMLFile))
			if err != nil {
				return File{}, fmt.Errorf("sources[%d]: %w", i, err)
			}
			src.BodyHTML = string(html)
		}
		f.Sources = append(f.Sources, src)
	}
	return f, nil
}

// Admin is the part of *template.Admin that seeding uses.
type Admin interface {
	CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error
	CreateVersion(ctx context.Context, key string, srcs []domain.TemplateSource) (int, []template.Warning, error)
	Publish(ctx context.Context, key string, version int) error
	Template(ctx context.Context, key string) (domain.TemplateInfo, error)
}

// Apply installs each file: it creates the template if it's missing, then, if
// nothing is published, creates a version from the file and publishes it. A
// template with an active version is left alone, so seeding never replaces
// what an operator published, and running it again changes nothing. (A crash
// between creating and publishing leaves an unpublished version; the next run
// creates and publishes another.) It returns the keys it published.
func Apply(ctx context.Context, admin Admin, files []File) ([]string, error) {
	var published []string
	for _, f := range files {
		err := admin.CreateTemplate(ctx, f.Key, f.Category, f.DefaultChannels)
		if err != nil && !errors.Is(err, domain.ErrConflict) {
			return published, fmt.Errorf("seed %s: %w", f.Key, err)
		}
		info, err := admin.Template(ctx, f.Key)
		if err != nil {
			return published, fmt.Errorf("seed %s: %w", f.Key, err)
		}
		if info.ActiveVersion != 0 {
			continue
		}
		version, _, err := admin.CreateVersion(ctx, f.Key, f.Sources)
		if err != nil {
			return published, fmt.Errorf("seed %s: %w", f.Key, err)
		}
		if err := admin.Publish(ctx, f.Key, version); err != nil {
			return published, fmt.Errorf("seed %s: %w", f.Key, err)
		}
		published = append(published, f.Key)
	}
	return published, nil
}
