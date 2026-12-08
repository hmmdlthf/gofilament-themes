package themes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// SettingKind is the input type of one section setting.
type SettingKind string

const (
	SettingText     SettingKind = "text"     // one line
	SettingTextarea SettingKind = "textarea" // plain text, several lines
	SettingRichText SettingKind = "richtext" // HTML from a rich editor; the host sanitises it
	SettingImage    SettingKind = "image"    // image URL (absolute http(s) or a /path)
	SettingURL      SettingKind = "url"      // link (absolute http(s), /path, #anchor, mailto:, tel:)
	SettingColor    SettingKind = "color"    // #rgb or #rrggbb
	SettingSelect   SettingKind = "select"   // one of Options
	SettingNumber   SettingKind = "number"   // float64, within Min/Max
	SettingToggle   SettingKind = "toggle"   // bool
	SettingProducts SettingKind = "products" // list of product ids (int64)
	SettingRef      SettingKind = "ref"      // id or slug of a host record (collection, category, promotion…), see RefType
	SettingList     SettingKind = "list"     // repeated items, each with Fields
)

// SettingOption is one choice of a select setting.
type SettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// SettingSpec describes one setting of a section type.
type SettingSpec struct {
	Key       string          `json:"key"`
	Label     string          `json:"label"`
	Kind      SettingKind     `json:"kind"`
	Help      string          `json:"help,omitempty"`
	Default   any             `json:"default,omitempty"`
	Required  bool            `json:"required,omitempty"`
	Options   []SettingOption `json:"options,omitempty"`    // select
	Min       *float64        `json:"min,omitempty"`        // number
	Max       *float64        `json:"max,omitempty"`        // number
	MaxLength int             `json:"max_length,omitempty"` // text kinds; 0 = no limit
	RefType   string          `json:"ref_type,omitempty"`   // ref: what the id points at, e.g. "collection"
	Fields    []SettingSpec   `json:"fields,omitempty"`     // list: the settings of each item
	MaxItems  int             `json:"max_items,omitempty"`  // list, products; 0 = no limit
}

// SectionSpec describes one section type a slot can show, with its settings.
type SectionSpec struct {
	Type        string        `json:"type"`
	Label       string        `json:"label"`
	Description string        `json:"description,omitempty"`
	Settings    []SettingSpec `json:"settings,omitempty"`
	// Max is how many of this type a page may have; 0 = no limit.
	Max int `json:"max,omitempty"`
}

// SectionInstance is one section a workspace placed on a slot, in order.
type SectionInstance struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Enabled  bool           `json:"enabled"`
	Settings map[string]any `json:"settings,omitempty"`
}

// SectionData is what a slot template gets for each enabled section: the
// instance's normalised settings plus whatever the host loaded for it
// (products, collections…). Render it with {{section .}}.
type SectionData struct {
	ID       string
	Type     string
	Settings map[string]any
	Data     any
}

// Setting returns a setting's value (nil when missing), for templates:
// {{.Setting "heading"}}.
func (s SectionData) Setting(key string) any {
	if s.Settings == nil {
		return nil
	}
	return s.Settings[key]
}

// Float returns n as a float64 when it is any Go number.
func Float(n any) (float64, bool) {
	switch v := n.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	}
	return 0, false
}

// FloatPtr is a helper for SettingSpec.Min / Max.
func FloatPtr(v float64) *float64 { return &v }

// SectionSpecFor returns the spec of a section type.
func (s SlotSpec) SectionSpecFor(typ string) (SectionSpec, bool) {
	for _, sp := range s.SectionSpecs {
		if sp.Type == typ {
			return sp, true
		}
	}
	return SectionSpec{}, false
}

// SectionNames lists every section name the slot can send: Sections plus
// the types of SectionSpecs, in order, without repeats.
func (s SlotSpec) SectionNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range s.Sections {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, sp := range s.SectionSpecs {
		if !seen[sp.Type] {
			seen[sp.Type] = true
			out = append(out, sp.Type)
		}
	}
	return out
}

var (
	reColor = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	reSlug  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

// NormalizeSettings checks settings against a section spec: it keeps only
// known keys, converts values to their kind (numbers from strings, bools
// from "true"…), fills defaults, and returns one error per invalid or
// missing required value. The returned map is safe to store and render.
func NormalizeSettings(spec SectionSpec, in map[string]any) (map[string]any, []string) {
	return normalizeFields(spec.Settings, in, "")
}

func normalizeFields(fields []SettingSpec, in map[string]any, prefix string) (map[string]any, []string) {
	out := map[string]any{}
	var errs []string
	for _, f := range fields {
		path := prefix + f.Key
		raw, present := in[f.Key]
		if !present || isEmpty(raw) {
			if f.Default != nil {
				out[f.Key] = f.Default
			} else if f.Required {
				errs = append(errs, fmt.Sprintf("%s is required", path))
			}
			continue
		}
		v, err := normalizeValue(f, raw, path)
		if len(err) > 0 {
			errs = append(errs, err...)
			continue
		}
		out[f.Key] = v
	}
	return out, errs
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	}
	return false
}

func normalizeValue(f SettingSpec, raw any, path string) (any, []string) {
	bad := func(format string, a ...any) (any, []string) {
		return nil, []string{path + " " + fmt.Sprintf(format, a...)}
	}
	switch f.Kind {
	case SettingText, SettingTextarea, SettingRichText:
		s, ok := raw.(string)
		if !ok {
			return bad("must be text")
		}
		if f.Kind == SettingText {
			s = strings.TrimSpace(s)
		}
		if f.MaxLength > 0 && len([]rune(s)) > f.MaxLength {
			return bad("must be at most %d characters", f.MaxLength)
		}
		return s, nil
	case SettingImage, SettingURL:
		s, ok := raw.(string)
		if !ok {
			return bad("must be a link")
		}
		s = strings.TrimSpace(s)
		if !linkAllowed(s, f.Kind == SettingURL) {
			if f.Kind == SettingImage {
				return bad("must be an http(s) image URL or a /path")
			}
			return bad("must be an http(s) URL, a /path, #anchor, mailto: or tel: link")
		}
		if f.MaxLength > 0 && len(s) > f.MaxLength {
			return bad("must be at most %d characters", f.MaxLength)
		}
		return s, nil
	case SettingColor:
		s, _ := raw.(string)
		s = strings.TrimSpace(s)
		if !reColor.MatchString(s) {
			return bad("must be a colour like #1f2937")
		}
		return strings.ToLower(s), nil
	case SettingSelect:
		s := strings.TrimSpace(fmt.Sprint(raw))
		for _, o := range f.Options {
			if o.Value == s {
				return s, nil
			}
		}
		vals := make([]string, 0, len(f.Options))
		for _, o := range f.Options {
			vals = append(vals, o.Value)
		}
		return bad("must be one of: %s", strings.Join(vals, ", "))
	case SettingNumber:
		n, ok := toFloat(raw)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return bad("must be a number")
		}
		if f.Min != nil && n < *f.Min {
			return bad("must be at least %v", *f.Min)
		}
		if f.Max != nil && n > *f.Max {
			return bad("must be at most %v", *f.Max)
		}
		return n, nil
	case SettingToggle:
		switch x := raw.(type) {
		case bool:
			return x, nil
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(x)); err == nil {
				return b, nil
			}
		}
		return bad("must be true or false")
	case SettingProducts:
		items, ok := raw.([]any)
		if !ok {
			if ids, ok2 := raw.([]int64); ok2 {
				items = make([]any, len(ids))
				for i, id := range ids {
					items[i] = id
				}
			} else {
				return bad("must be a list of product ids")
			}
		}
		if f.MaxItems > 0 && len(items) > f.MaxItems {
			return bad("can have at most %d products", f.MaxItems)
		}
		ids := make([]int64, 0, len(items))
		seen := map[int64]bool{}
		for _, it := range items {
			n, ok := toFloat(it)
			if !ok || n <= 0 || n != math.Trunc(n) {
				return bad("must be a list of product ids")
			}
			id := int64(n)
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		return ids, nil
	case SettingRef:
		s := strings.TrimSpace(fmt.Sprint(raw))
		if n, ok := toFloat(raw); ok {
			s = strconv.FormatInt(int64(n), 10)
		}
		if !reSlug.MatchString(s) {
			return bad("must be an id or slug")
		}
		return s, nil
	case SettingList:
		items, ok := raw.([]any)
		if !ok {
			if ms, ok2 := raw.([]map[string]any); ok2 {
				items = make([]any, len(ms))
				for i, m := range ms {
					items[i] = m
				}
			} else {
				return bad("must be a list")
			}
		}
		if f.MaxItems > 0 && len(items) > f.MaxItems {
			return bad("can have at most %d items", f.MaxItems)
		}
		out := make([]any, 0, len(items))
		var errs []string
		for i, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				errs = append(errs, fmt.Sprintf("%s.%d must be an object", path, i))
				continue
			}
			nm, e := normalizeFields(f.Fields, m, fmt.Sprintf("%s.%d.", path, i))
			errs = append(errs, e...)
			out = append(out, nm)
		}
		if len(errs) > 0 {
			return nil, errs
		}
		return out, nil
	}
	return bad("has an unknown setting kind %q", f.Kind)
}

func toFloat(v any) (float64, bool) {
	if f, ok := Float(v); ok {
		return f, true
	}
	if s, ok := v.(string); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		return f, err == nil
	}
	return 0, false
}

func linkAllowed(s string, link bool) bool {
	l := strings.ToLower(s)
	switch {
	case strings.HasPrefix(l, "https://"), strings.HasPrefix(l, "http://"):
		return !strings.ContainsAny(s, " \t\n\"'<>")
	case strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//"):
		return !strings.ContainsAny(s, " \t\n\"'<>")
	case link && (strings.HasPrefix(s, "#") || strings.HasPrefix(l, "mailto:") || strings.HasPrefix(l, "tel:")):
		return !strings.ContainsAny(s, "\t\n\"'<>")
	}
	return false
}

// NormalizeSections checks a workspace's sections for a slot: it gives
// sections without an id a new one, normalises each one's settings against
// its type, and enforces each type's Max. Sections of unknown types are
// kept (so nothing is lost) but reported. It returns the cleaned list and
// one error per problem; store the list only when there are no errors.
func NormalizeSections(slot SlotSpec, in []SectionInstance) ([]SectionInstance, []string) {
	out := make([]SectionInstance, 0, len(in))
	var errs []string
	count := map[string]int{}
	ids := map[string]bool{}
	for i, sec := range in {
		sec.Type = strings.TrimSpace(sec.Type)
		label := fmt.Sprintf("section %d (%s)", i+1, sec.Type)
		if sec.ID == "" || ids[sec.ID] {
			sec.ID = NewSectionID()
		}
		ids[sec.ID] = true
		spec, ok := slot.SectionSpecFor(sec.Type)
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: unknown section type; available: %s", label, strings.Join(slot.SectionNames(), ", ")))
			out = append(out, sec)
			continue
		}
		count[sec.Type]++
		if spec.Max > 0 && count[sec.Type] > spec.Max {
			errs = append(errs, fmt.Sprintf("%s: at most %d %s section(s) per page", label, spec.Max, spec.Label))
		}
		settings, e := NormalizeSettings(spec, sec.Settings)
		for _, m := range e {
			errs = append(errs, label+": "+m)
		}
		sec.Settings = settings
		out = append(out, sec)
	}
	return out, errs
}

// NewSectionID returns a short random id for a section instance.
func NewSectionID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "s" + hex.EncodeToString(b[:])
}

// SaveSections normalises sections against the slot's section specs and
// stores them through Config.Sections. Nothing is stored when there are
// validation errors; they are returned instead.
func (e *Engine) SaveSections(ctx context.Context, tenantID, slot string, in []SectionInstance) ([]SectionInstance, []string, error) {
	if e.cfg.Sections == nil {
		return nil, nil, fmt.Errorf("themes: no section store configured")
	}
	spec, ok := e.cfg.Contract.Slot(slot)
	if !ok || len(spec.SectionSpecs) == 0 {
		return nil, []string{fmt.Sprintf("slot %q has no sections", slot)}, nil
	}
	out, errs := NormalizeSections(spec, in)
	if len(errs) > 0 {
		return out, errs, nil
	}
	if err := e.cfg.Sections.SaveSections(ctx, tenantID, slot, out); err != nil {
		return nil, nil, err
	}
	return out, nil, nil
}

// Sections returns the configured section store (nil when none).
func (e *Engine) Sections() SectionStore { return e.cfg.Sections }

// SectionSlots lists the slots that have section types.
func (e *Engine) SectionSlots() []string {
	var out []string
	for _, s := range e.cfg.Contract.Slots {
		if len(s.SectionSpecs) > 0 {
			out = append(out, s.Name)
		}
	}
	return out
}
