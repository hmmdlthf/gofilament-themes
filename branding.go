package themes

// Branding is how the MCP server and the OAuth consent screen present
// themselves to a remote connector (Claude.ai, Gemini): the workspace's own
// brand, already resolved by the host app (workspace, then partner, then
// platform). Empty fields fall back to Contract.AppName / defaults.
type Branding struct {
	// Name is the display name (store or workspace brand name).
	Name string `json:"name"`
	// Tagline is an optional one-line description.
	Tagline string `json:"tagline,omitempty"`
	// LogoURL, IconURL and FaviconURL are absolute URLs when set.
	LogoURL    string `json:"logo_url,omitempty"`
	IconURL    string `json:"icon_url,omitempty"`
	FaviconURL string `json:"favicon_url,omitempty"`
	// PrimaryColor and AccentColor are CSS colours ("#4F46E5").
	PrimaryColor string `json:"primary_color,omitempty"`
	AccentColor  string `json:"accent_color,omitempty"`
	// WebsiteURL is the workspace's public site.
	WebsiteURL string `json:"website_url,omitempty"`
	// PoweredBy names who provides the service (a reseller or the
	// platform); empty hides the "powered by" line.
	PoweredBy string `json:"powered_by,omitempty"`
	// Currency is the store currency, for themes://brand.
	Currency string `json:"currency,omitempty"`
}

// Icon returns the best square image: icon, then favicon, then logo.
func (b Branding) Icon() string {
	for _, v := range []string{b.IconURL, b.FaviconURL, b.LogoURL} {
		if v != "" {
			return v
		}
	}
	return ""
}
