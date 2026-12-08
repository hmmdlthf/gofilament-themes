// Package themesfilament puts gofilament-themes sections in GoFilament
// panels: a forms.Builder generated from a slot's section types, and the
// conversion between its rows and stored section instances.
//
//	b := themesfilament.SectionsBuilder("homepage_sections", slot.SectionSpecs, opts)
//	rows := themesfilament.SectionRows(stored, opts)        // form state
//	secs := themesfilament.SectionsFromRows(data["homepage_sections"], opts)
//	clean, errs := themes.NormalizeSections(slot, secs)    // then save clean
package themesfilament

import (
	"context"
	"fmt"
	"strings"

	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/golaravel/pkg/storage"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// Options tunes the generated form.
type Options struct {
	// ImageDisk and ImageDirectory store uploaded section images; default
	// "public" and "sections". Settings keep the image's permanent URL, so
	// the disk must be public (no signed links).
	ImageDisk      string
	ImageDirectory string
	// ImageMaxKB limits uploads (default 5120).
	ImageMaxKB int64
	// RefOptions lists the choices of a ref setting by its RefType
	// ("collection", "category", "branch"…); nil or a nil result shows a
	// text input for the id or slug.
	RefOptions func(refType string) forms.OptionsFunc
	// ProductOptions lists products for products settings; nil shows a
	// comma-separated id input.
	ProductOptions forms.OptionsFunc
	// EnabledLabel labels each block's on/off switch (default "Show on the page").
	EnabledLabel string
}

func (o Options) disk() string {
	if o.ImageDisk == "" {
		return "public"
	}
	return o.ImageDisk
}

const (
	keyID      = "section_id"
	keyEnabled = "section_enabled"
)

// SectionsBuilder returns a Builder with one block per section type; each
// block has the type's settings plus a hidden id and an on/off switch.
func SectionsBuilder(name string, specs []themes.SectionSpec, o Options) *forms.RepeaterComponent {
	blocks := make([]*forms.BuilderBlock, 0, len(specs))
	for _, sp := range specs {
		label := o.EnabledLabel
		if label == "" {
			label = "Show on the page"
		}
		schema := []forms.Component{
			forms.Hidden(keyID),
			forms.Toggle(keyEnabled).Label(label).Default(true),
		}
		schema = append(schema, fieldsFor(sp.Settings, o)...)
		b := forms.Block(sp.Type).Label(sp.Label).Schema(schema...)
		if sp.Max > 0 {
			b = b.MaxItems(sp.Max)
		}
		blocks = append(blocks, b)
	}
	return forms.Builder(name).Blocks(blocks...)
}

func fieldsFor(specs []themes.SettingSpec, o Options) []forms.Component {
	out := make([]forms.Component, 0, len(specs))
	for _, s := range specs {
		if c := fieldFor(s, o); c != nil {
			out = append(out, c)
		}
	}
	return out
}

func label(s themes.SettingSpec) string {
	if s.Label != "" {
		return s.Label
	}
	return s.Key
}

func options(opts []themes.SettingOption) []forms.Option {
	out := make([]forms.Option, 0, len(opts))
	for _, op := range opts {
		l := op.Label
		if l == "" {
			l = op.Value
		}
		out = append(out, forms.Option{Value: op.Value, Label: l})
	}
	return out
}

func fieldFor(s themes.SettingSpec, o Options) forms.Component {
	switch s.Kind {
	case themes.SettingText, themes.SettingURL:
		f := forms.TextInput(s.Key).Label(label(s))
		if s.MaxLength > 0 {
			f = f.MaxLength(s.MaxLength)
		}
		if d, ok := s.Default.(string); ok && d != "" {
			f = f.Default(d)
		}
		if s.Kind == themes.SettingURL {
			f = f.Placeholder("/shop or https://…")
		}
		if s.Help != "" {
			f = f.HelperText(s.Help)
		}
		return f.Required(s.Required)
	case themes.SettingTextarea, themes.SettingRichText:
		f := forms.Textarea(s.Key).Label(label(s)).Rows(4)
		if d, ok := s.Default.(string); ok && d != "" {
			f = f.Default(d)
		}
		return f.Required(s.Required)
	case themes.SettingImage:
		dir := o.ImageDirectory
		if dir == "" {
			dir = "sections"
		}
		max := o.ImageMaxKB
		if max <= 0 {
			max = 5120
		}
		f := forms.ImageUpload(s.Key).Label(label(s)).Disk(o.disk()).Directory(dir).MaxSize(max).
			ImageResizeTargetWidth(2400).ImageResizeTargetHeight(2400)
		if s.Help != "" {
			f = f.HelperText(s.Help)
		}
		return f.Required(s.Required)
	case themes.SettingColor:
		f := forms.ColorPicker(s.Key).Label(label(s))
		if d, ok := s.Default.(string); ok && d != "" {
			f = f.Default(d)
		}
		return f
	case themes.SettingSelect:
		f := forms.Select(s.Key).Label(label(s)).OptionList(options(s.Options)...)
		if s.Default != nil {
			f = f.Default(fmt.Sprint(s.Default))
		}
		return f.Required(s.Required)
	case themes.SettingNumber:
		f := forms.TextInput(s.Key).Label(label(s)).Numeric()
		if s.Default != nil {
			f = f.Default(s.Default)
		}
		if s.Min != nil && s.Max != nil {
			f = f.HelperText(fmt.Sprintf("%v to %v", *s.Min, *s.Max))
		}
		return f.Required(s.Required)
	case themes.SettingToggle:
		def, _ := s.Default.(bool)
		return forms.Toggle(s.Key).Label(label(s)).Default(def)
	case themes.SettingProducts:
		if o.ProductOptions != nil {
			return forms.Select(s.Key).Label(label(s)).Multiple().Searchable().OptionsUsing(o.ProductOptions)
		}
		return forms.TextInput(s.Key).Label(label(s)).HelperText("Product ids, separated by commas")
	case themes.SettingRef:
		if o.RefOptions != nil {
			if fn := o.RefOptions(s.RefType); fn != nil {
				return forms.Select(s.Key).Label(label(s)).Searchable().OptionsUsing(fn).Required(s.Required)
			}
		}
		return forms.TextInput(s.Key).Label(label(s)).HelperText("Id or slug").Required(s.Required)
	case themes.SettingList:
		r := forms.Repeater(s.Key).Label(label(s)).Schema(fieldsFor(s.Fields, o)...)
		if s.MaxItems > 0 {
			r = r.MaxItems(s.MaxItems)
		}
		return r
	}
	return nil
}

// SectionRows turns stored sections into Builder rows (form state). Image
// URLs on the image disk become stored paths again, so the upload field
// shows the file.
func SectionRows(secs []themes.SectionInstance, specs []themes.SectionSpec, o Options) []any {
	rows := make([]any, 0, len(secs))
	for _, sec := range secs {
		row := map[string]any{forms.BuilderTypeKey: sec.Type, keyID: sec.ID, keyEnabled: sec.Enabled}
		var settings []themes.SettingSpec
		for _, sp := range specs {
			if sp.Type == sec.Type {
				settings = sp.Settings
			}
		}
		for k, v := range sec.Settings {
			row[k] = toForm(settingNamed(settings, k), v, o)
		}
		rows = append(rows, row)
	}
	return rows
}

// SectionsFromRows turns submitted Builder rows into section instances
// (image paths become public URLs, product id text becomes ids). Normalise
// the result with themes.NormalizeSections before storing it.
func SectionsFromRows(raw any, specs []themes.SectionSpec, o Options) []themes.SectionInstance {
	var rows []map[string]any
	switch x := raw.(type) {
	case []any:
		for _, it := range x {
			if m, ok := it.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	case []map[string]any:
		rows = x
	}
	out := make([]themes.SectionInstance, 0, len(rows))
	for _, row := range rows {
		typ, _ := row[forms.BuilderTypeKey].(string)
		sec := themes.SectionInstance{Type: typ, Enabled: true, Settings: map[string]any{}}
		if id, ok := row[keyID].(string); ok {
			sec.ID = id
		}
		if en, ok := row[keyEnabled].(bool); ok {
			sec.Enabled = en
		}
		var settings []themes.SettingSpec
		for _, sp := range specs {
			if sp.Type == typ {
				settings = sp.Settings
			}
		}
		for k, v := range row {
			if k == forms.BuilderTypeKey || k == keyID || k == keyEnabled {
				continue
			}
			sec.Settings[k] = fromForm(settingNamed(settings, k), v, o)
		}
		out = append(out, sec)
	}
	return out
}

func settingNamed(specs []themes.SettingSpec, key string) themes.SettingSpec {
	for _, s := range specs {
		if s.Key == key {
			return s
		}
	}
	return themes.SettingSpec{}
}

func toForm(s themes.SettingSpec, v any, o Options) any {
	switch s.Kind {
	case themes.SettingImage:
		if str, ok := v.(string); ok {
			return imagePath(str, o)
		}
	case themes.SettingList:
		return mapList(v, func(m map[string]any) map[string]any {
			out := map[string]any{}
			for k, iv := range m {
				out[k] = toForm(settingNamed(s.Fields, k), iv, o)
			}
			return out
		})
	}
	return v
}

func fromForm(s themes.SettingSpec, v any, o Options) any {
	switch s.Kind {
	case themes.SettingImage:
		if str, ok := v.(string); ok && str != "" {
			if u := publicURL(o.disk(), str); u != "" {
				return u
			}
			return str // disk without URLs: validation reports it
		}
	case themes.SettingProducts:
		if str, ok := v.(string); ok { // text input fallback
			var ids []any
			for _, p := range strings.Split(str, ",") {
				if p = strings.TrimSpace(p); p != "" {
					ids = append(ids, p)
				}
			}
			return ids
		}
	case themes.SettingList:
		return mapList(v, func(m map[string]any) map[string]any {
			out := map[string]any{}
			for k, iv := range m {
				out[k] = fromForm(settingNamed(s.Fields, k), iv, o)
			}
			return out
		})
	}
	return v
}

func mapList(v any, fn func(map[string]any) map[string]any) any {
	var items []map[string]any
	switch x := v.(type) {
	case []any:
		for _, it := range x {
			if m, ok := it.(map[string]any); ok {
				items = append(items, m)
			}
		}
	case []map[string]any:
		items = x
	default:
		return v
	}
	out := make([]any, 0, len(items))
	for _, m := range items {
		out = append(out, fn(m))
	}
	return out
}

// imagePath reverses StorageURL for files on the image disk; other URLs
// (pasted links, other disks) are kept.
func imagePath(u string, o Options) string {
	probe := publicURL(o.disk(), "x")
	if prefix, ok := strings.CutSuffix(probe, "x"); ok && prefix != "" && strings.HasPrefix(u, prefix) && !strings.Contains(probe, "?") {
		return strings.TrimPrefix(u, prefix)
	}
	return u
}

// publicURL is the file's permanent URL on disk (the disk must be public:
// settings keep the URL, so signed links would expire). Absolute URLs and
// /paths are returned as they are.
func publicURL(disk, p string) string {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	d := storage.Disk(disk)
	if d == nil {
		return ""
	}
	return d.URL(p)
}

// RefOptionsFunc is a helper for Options.RefOptions over a fixed loader.
func RefOptionsFunc(load func(ctx context.Context, refType string) []forms.Option) func(string) forms.OptionsFunc {
	return func(refType string) forms.OptionsFunc {
		return func(ctx context.Context) []forms.Option { return load(ctx, refType) }
	}
}
