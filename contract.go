package themes

import (
	"context"
	"html/template"
	"io/fs"

	"github.com/hmmdlthf/golaravel/pkg/ai/photoprompt"
)

// SlotSpec describes one storefront page slot in the host application's contract.
type SlotSpec struct {
	Name          string
	Label         string
	Description   string
	RoutePattern  string
	MockData      any
	RequiredHooks []string
	AllowJS       bool
	// Sections lists the section names the host can send to this slot in
	// its section list (for example "hero", "featured_products"). When set,
	// validation warns about templates that compare against other names.
	Sections []string
	// SectionsField is the data field holding the section list; default
	// "Sections".
	SectionsField string
	// SectionAliases maps other names for a section (old names, or names
	// themes commonly guess) to the real name, so validation can point to
	// it and hosts can keep such themes working (WithSectionAliases).
	SectionAliases map[string]string
	// SectionSpecs describe section types with settings (contract v2). Their
	// types count as section names too.
	SectionSpecs []SectionSpec
	// SectionItemsField is the data field holding []SectionData (default
	// "SectionItems"); templates range over it and call {{section .}}.
	SectionItemsField string
}

// Contract defines all storefront slots, allowlisted template functions,
// and embedded default fallback templates supplied by the host application.
type Contract struct {
	AppName    string
	Version    string
	FuncMap    template.FuncMap
	Slots      []SlotSpec
	DefaultFS  fs.FS
	DefaultMap map[string]string
}

// Slot returns the SlotSpec matching name.
func (c Contract) Slot(name string) (SlotSpec, bool) {
	for _, s := range c.Slots {
		if s.Name == name {
			return s, true
		}
	}
	return SlotSpec{}, false
}

// BrandContext provides live tenant branding and sample items to Prompt Studio and MCP.
type BrandContext struct {
	BrandName    string `json:"brand_name"`
	LogoURL      string `json:"logo_url,omitempty"`
	PrimaryColor string `json:"primary_color,omitempty"`
	AccentColor  string `json:"accent_color,omitempty"`
	Currency     string `json:"currency,omitempty"`
	SampleItems  []any  `json:"sample_items,omitempty"`
}

// Config configures a gofilament-themes Engine.
type Config struct {
	Contract           Contract
	Store              ThemeStore
	PreviewSecret      string
	CacheCapacity      int
	AllowedScriptHosts []string
	PrivateGate        func(ctx context.Context) bool
	BrandContextFn     func(ctx context.Context) (BrandContext, error)
	// Sections stores each workspace's sections per slot (host-owned data,
	// e.g. a settings row). Optional; it enables the section AI tools and
	// Engine.SaveSections.
	Sections SectionStore
	// OnInstall runs after Engine.Install made a theme the workspace's
	// storefront theme; hosts apply the theme's default sections there
	// (when opts.ApplyDefaults) and any other settings.
	OnInstall func(ctx context.Context, tenantID string, th Theme, opts InstallOptions) error
	// PhotoStyles are the product photo styles of a workspace whose theme
	// has none, or that has no theme (th is nil). Optional.
	PhotoStyles func(ctx context.Context, tenantID string, th *Theme) []photoprompt.Style
}

// SectionStore reads and writes a workspace's sections for a slot.
type SectionStore interface {
	GetSections(ctx context.Context, tenantID, slot string) ([]SectionInstance, error)
	SaveSections(ctx context.Context, tenantID, slot string, sections []SectionInstance) error
}
