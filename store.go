package themes

import (
	"context"
	"errors"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/ai/photoprompt"
)

// ErrNotFound is returned when a requested theme, template, or install does not exist.
var ErrNotFound = errors.New("themes: not found")

// Visibility controls who can read and install a theme.
type Visibility string

const (
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
	VisibilityPartner Visibility = "partner"
)

// ModerationStatus tracks public library review state.
type ModerationStatus string

const (
	ModerationDraft         ModerationStatus = "draft"
	ModerationPendingReview ModerationStatus = "pending_review"
	ModerationApproved      ModerationStatus = "approved"
	ModerationRejected      ModerationStatus = "rejected"
)

// Theme represents a versioned storefront theme package.
type Theme struct {
	ID               int64            `json:"id"`
	OwnerTenantID    *string          `json:"owner_tenant_id,omitempty"`
	OwnerPartnerID   *string          `json:"owner_partner_id,omitempty"`
	AuthorName       string           `json:"author_name"`
	Name             string           `json:"name"`
	Slug             string           `json:"slug"`
	Description      string           `json:"description"`
	PreviewImageURL  string           `json:"preview_image_url,omitempty"`
	ContractVersion  string           `json:"contract_version"`
	Visibility       Visibility       `json:"visibility"`
	ModerationStatus ModerationStatus `json:"moderation_status"`
	ModerationNotes  string           `json:"moderation_notes,omitempty"`
	IsPaidPrivate    bool             `json:"is_paid_private"`
	ActiveVersion    int              `json:"active_version"`
	DraftVersion     int              `json:"draft_version"`
	ForkedFromID     *int64           `json:"forked_from_id,omitempty"`
	InstallCount     int              `json:"install_count"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	// IsSystem marks a platform starter theme (no owner): read-only for
	// workspaces, which copy (fork) it to edit.
	IsSystem bool `json:"is_system"`
	// Category groups themes in the gallery (e.g. "Fashion", "Grocery").
	Category string `json:"category,omitempty"`
	// Defaults are applied to a workspace when it installs the theme.
	Defaults ThemeDefaults `json:"defaults"`
}

// ThemeDefaults is what a theme brings besides slot templates: design
// tokens, extra CSS for the host's default templates, and page sections.
type ThemeDefaults struct {
	// CSSVars are custom properties ("--accent": "#0f766e") written on :root.
	CSSVars map[string]string `json:"css_vars,omitempty"`
	// CSS is extra stylesheet text for the storefront (no scripts).
	CSS string `json:"css,omitempty"`
	// Sections are each slot's default sections ("landing": [...]).
	Sections map[string][]SectionInstance `json:"sections,omitempty"`
	// PhotoStyles say how product photos should look in this theme: a few
	// variations a shop picks from. photoprompt.Build turns one into a
	// prompt for an image AI. See Engine.PhotoStyles.
	PhotoStyles []photoprompt.Style `json:"photo_styles,omitempty"`
}

// ThemeTemplate stores HTML for a single slot and version of a theme.
type ThemeTemplate struct {
	ID               int64     `json:"id"`
	ThemeID          int64     `json:"theme_id"`
	Version          int       `json:"version"`
	SlotName         string    `json:"slot_name"`
	HTMLContent      string    `json:"html_content"`
	ValidationPassed bool      `json:"validation_passed"`
	ValidationErrors []string  `json:"validation_errors,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ThemeInstall records which theme and version a tenant currently activates.
type ThemeInstall struct {
	TenantID      string            `json:"tenant_id"`
	ThemeID       int64             `json:"theme_id"`
	PinnedVersion int               `json:"pinned_version"`
	CustomCSSVars map[string]string `json:"custom_css_vars,omitempty"`
	UpdatedAt     time.Time         `json:"updated_at"`
}

// ThemeFilter filters theme listings.
type ThemeFilter struct {
	Scope    string // "mine", "library", "moderation"
	Category string // only this gallery category
	Search   string
	Limit    int
	Offset   int
}

// ThemeStore persists themes, versioned slot templates, and tenant installs.
type ThemeStore interface {
	ListThemes(ctx context.Context, tenantID, partnerID string, filter ThemeFilter) ([]Theme, int, error)
	GetTheme(ctx context.Context, themeID int64) (*Theme, error)
	CreateTheme(ctx context.Context, t Theme) (*Theme, error)
	UpdateTheme(ctx context.Context, t Theme) (*Theme, error)
	DeleteTheme(ctx context.Context, themeID int64) error

	GetSlotTemplate(ctx context.Context, themeID int64, version int, slotName string) (*ThemeTemplate, error)
	ListSlotTemplates(ctx context.Context, themeID int64, version int) ([]ThemeTemplate, error)
	UpsertSlotTemplate(ctx context.Context, tpl ThemeTemplate) (*ThemeTemplate, error)

	PublishTheme(ctx context.Context, themeID int64, submitPublic bool) (*Theme, error)
	ModerateTheme(ctx context.Context, themeID int64, status ModerationStatus, notes string) (*Theme, error)
	ForkTheme(ctx context.Context, sourceThemeID int64, newOwnerTenantID, newOwnerPartnerID, authorName, newName string, vis Visibility) (*Theme, error)

	GetInstall(ctx context.Context, tenantID string) (*ThemeInstall, error)
	SetInstall(ctx context.Context, install ThemeInstall) error
	ClearInstall(ctx context.Context, tenantID string) error
}
