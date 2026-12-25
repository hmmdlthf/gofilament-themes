package themesfilament

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/hmmdlthf/golaravel/pkg/storage"

	themes "github.com/hmmdlthf/gofilament-themes"
)

func TestThumbnail(t *testing.T) {
	defer storage.Swap("public", storage.NewMemoryDriver("/storage"))()
	var o ResourceOptions
	for value, want := range map[string]string{
		"":                            "",
		"/shop/assets/theme-volt.jpg": "https://shop.test/shop/assets/theme-volt.jpg",
		"themes/mine.png":             "https://shop.test/storage/themes/mine.png",
		"https://cdn.test/a.png":      "https://cdn.test/a.png",
	} {
		if got := o.thumbnail(value, "https://shop.test"); got != want {
			t.Errorf("%q: got %q, want %q", value, got, want)
		}
	}
	o.ThumbnailURL = func(v string) string { return "/small/" + v }
	if got := o.thumbnail("a.png", "https://shop.test"); got != "https://shop.test/small/a.png" {
		t.Errorf("host's link: %q", got)
	}
}

func TestThumbnailField(t *testing.T) {
	raw, _ := json.Marshal(forms.Describe(context.Background(), []forms.Component{ResourceOptions{}.thumbnailField()}))
	if s := string(raw); !strings.Contains(s, `"name":"preview_image_url"`) || !strings.Contains(s, `"type":"image"`) {
		t.Errorf("default field: %s", s)
	}
	o := ResourceOptions{ThumbnailField: func(name string) forms.Component { return forms.TextInput(name) }}
	raw, _ = json.Marshal(forms.Describe(context.Background(), []forms.Component{o.thumbnailField()}))
	if !strings.Contains(string(raw), `"type":"text"`) {
		t.Errorf("host's field: %s", raw)
	}
}

func TestThemeState(t *testing.T) {
	for want, r := range map[string]ThemeRow{
		"Private":                              {Visibility: string(themes.VisibilityPrivate), ActiveVersion: 1, Compatibility: "compatible"},
		"Private · not published yet":          {Visibility: string(themes.VisibilityPrivate)},
		"Public after review":                  {Visibility: string(themes.VisibilityPublic), ActiveVersion: 1, ModerationStatus: string(themes.ModerationDraft)},
		"Public":                               {Visibility: string(themes.VisibilityPublic), ActiveVersion: 1, ModerationStatus: string(themes.ModerationApproved)},
		"Partner · 1 slot(s) fail and are bad": {Visibility: string(themes.VisibilityPartner), ActiveVersion: 1, Compatibility: "1 slot(s) fail and are bad"},
	} {
		if got := r.state(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
