package template

import (
	"context"

	"github.com/zeayush/notification-system-go/internal/domain"
)

// SourceStore loads template sources for rendering.
type SourceStore interface {
	// Source returns the exact source, or domain.ErrNotFound.
	Source(ctx context.Context, ref domain.TemplateRef) (domain.TemplateSource, error)
}

// MetaStore loads the accept-time view of a template.
type MetaStore interface {
	// ActiveMeta returns domain.ErrTemplateNotFound if the key is unknown or
	// nothing is published.
	ActiveMeta(ctx context.Context, key string) (domain.TemplateMeta, error)
	// VersionMeta is the same for one version, published or not;
	// domain.ErrTemplateNotFound if it doesn't exist.
	VersionMeta(ctx context.Context, key string, version int) (domain.TemplateMeta, error)
}

// AdminStore manages templates and their versions.
type AdminStore interface {
	// CreateTemplate returns domain.ErrConflict if the key exists and a
	// *domain.ValidationError for an unknown category.
	CreateTemplate(ctx context.Context, key, category string, defaults []domain.Channel) error
	// CreateVersion stores srcs as the template's next version and returns its
	// number; domain.ErrTemplateNotFound if the key is unknown.
	CreateVersion(ctx context.Context, key string, srcs []domain.TemplateSource) (int, error)
	// Publish makes version active; domain.ErrNotFound if it doesn't exist.
	Publish(ctx context.Context, key string, version int) error
	// Template returns domain.ErrTemplateNotFound for an unknown key.
	Template(ctx context.Context, key string) (domain.TemplateInfo, error)
	// VersionSources returns domain.ErrNotFound for an unknown version.
	VersionSources(ctx context.Context, key string, version int) ([]domain.TemplateSource, error)
}
