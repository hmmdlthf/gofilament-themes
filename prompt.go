package themes

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// FieldSchema describes a reflected field or map key available inside a slot template.
type FieldSchema struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	Children []FieldSchema `json:"children,omitempty"`
}

// SlotContractDoc is the machine-readable schema for one storefront slot.
type SlotContractDoc struct {
	Name          string        `json:"name"`
	Label         string        `json:"label"`
	Description   string        `json:"description"`
	RoutePattern  string        `json:"route_pattern"`
	RequiredHooks []string      `json:"required_hooks,omitempty"`
	AllowJS       bool          `json:"allow_js"`
	Sections      []string      `json:"sections,omitempty"`
	SectionTypes  []SectionSpec `json:"section_types,omitempty"`
	Fields        []FieldSchema `json:"fields"`
}

// ContractDoc is the full machine-readable template contract exposed to MCP and Prompt Studio.
type ContractDoc struct {
	AppName string            `json:"app_name"`
	Version string            `json:"version"`
	Funcs   []string          `json:"funcs"`
	Slots   []SlotContractDoc `json:"slots"`
}

// InspectMockData reflects v (struct, pointer, slice, or map[string]any) into a FieldSchema tree.
func InspectMockData(v any) []FieldSchema {
	if v == nil {
		return nil
	}
	return inspectValue(reflect.ValueOf(v), 0)
}

func inspectValue(rv reflect.Value, depth int) []FieldSchema {
	if !rv.IsValid() || depth > 4 {
		return nil
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}

	switch rv.Kind() {
	case reflect.Struct:
		rt := rv.Type()
		out := make([]FieldSchema, 0, rt.NumField())
		for i := 0; i < rt.NumField(); i++ {
			sf := rt.Field(i)
			if !sf.IsExported() {
				continue
			}
			ft := sf.Type
			fs := FieldSchema{Name: sf.Name, Type: ft.String()}
			fs.Children = inspectType(ft, depth+1)
			out = append(out, fs)
		}
		return out
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil
		}
		keys := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		out := make([]FieldSchema, 0, len(keys))
		for _, k := range keys {
			mv := rv.MapIndex(reflect.ValueOf(k))
			fs := FieldSchema{Name: k, Type: "any"}
			if mv.IsValid() && !mv.IsZero() {
				// Only interface values (map[string]any) need unwrapping;
				// typed maps (map[string]string, map[string]T) hold the value
				// directly and Elem() would panic on them.
				elem := mv
				if elem.Kind() == reflect.Interface {
					elem = elem.Elem()
				}
				if elem.IsValid() {
					fs.Type = elem.Type().String()
					fs.Children = inspectValue(elem, depth+1)
				}
			} else if mv.IsValid() && mv.Kind() != reflect.Interface {
				fs.Type = mv.Type().String()
			}
			out = append(out, fs)
		}
		return out
	default:
		return nil
	}
}

func inspectType(rt reflect.Type, depth int) []FieldSchema {
	if depth > 4 {
		return nil
	}
	for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice || rt.Kind() == reflect.Array {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct || rt.PkgPath() == "time" {
		return nil
	}
	out := make([]FieldSchema, 0, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		out = append(out, FieldSchema{
			Name:     sf.Name,
			Type:     sf.Type.String(),
			Children: inspectType(sf.Type, depth+1),
		})
	}
	return out
}

// BuildContractDoc produces the full machine-readable ContractDoc from c.
func BuildContractDoc(c Contract) ContractDoc {
	funcs := make([]string, 0, len(c.FuncMap))
	for k := range c.FuncMap {
		funcs = append(funcs, k)
	}
	if _, ok := c.FuncMap[SectionFuncName]; !ok {
		for _, sl := range c.Slots {
			if len(sl.SectionSpecs) > 0 {
				funcs = append(funcs, SectionFuncName)
				break
			}
		}
	}
	sort.Strings(funcs)

	slots := make([]SlotContractDoc, 0, len(c.Slots))
	for _, s := range c.Slots {
		slots = append(slots, SlotContractDoc{
			Name:          s.Name,
			Label:         s.Label,
			Description:   s.Description,
			RoutePattern:  s.RoutePattern,
			RequiredHooks: s.RequiredHooks,
			AllowJS:       s.AllowJS,
			Sections:      s.SectionNames(),
			SectionTypes:  s.SectionSpecs,
			Fields:        InspectMockData(s.MockData),
		})
	}
	return ContractDoc{
		AppName: c.AppName,
		Version: c.Version,
		Funcs:   funcs,
		Slots:   slots,
	}
}

// ContractSchemaJSON serializes BuildContractDoc(c) as indented JSON.
func ContractSchemaJSON(c Contract) ([]byte, error) {
	return json.MarshalIndent(BuildContractDoc(c), "", "  ")
}

// PromptOptions customizes the Master Prompt generated for external LLMs.
type PromptOptions struct {
	Vibe       string
	SlotNames  []string
	Brand      BrandContext
	ExtraNotes string
}

// BuildMasterPrompt builds a copy-ready LLM prompt from the Contract and tenant BrandContext.
func BuildMasterPrompt(c Contract, opts PromptOptions) string {
	doc := BuildContractDoc(c)
	wanted := map[string]bool{}
	for _, name := range opts.SlotNames {
		if strings.TrimSpace(name) != "" {
			wanted[strings.TrimSpace(name)] = true
		}
	}

	var b strings.Builder
	b.WriteString("Design a modern, responsive, Shopify-grade e-commerce storefront as self-contained Go `html/template` HTML files.\n\n")
	b.WriteString("STRICT RULES:\n")
	b.WriteString("1. Output each requested slot in its own fenced ```html code block labeled with `<slot>.html`.\n")
	b.WriteString("2. Use ONLY the listed Go template fields and functions (`" + strings.Join(doc.Funcs, "`, `") + "`).\n")
	b.WriteString("3. Keep all Required Hooks (exact IDs, form actions, and API fetch paths) intact.\n")
	b.WriteString("4. Use inline CSS (CSS custom properties + dark-mode support) and vanilla JS/relative URLs only—no external build tools or third-party `<script src>`.\n\n")

	if opts.Vibe != "" {
		b.WriteString("DESIGN VIBE: " + opts.Vibe + "\n")
	}
	if opts.Brand.BrandName != "" {
		fmt.Fprintf(&b, "BRAND CONTEXT: Name=%q, Primary=%q, Accent=%q, Currency=%q\n",
			opts.Brand.BrandName, opts.Brand.PrimaryColor, opts.Brand.AccentColor, opts.Brand.Currency)
	}
	if opts.ExtraNotes != "" {
		b.WriteString("EXTRA NOTES: " + opts.ExtraNotes + "\n")
	}
	b.WriteString("\nSLOTS TO GENERATE:\n")

	for _, s := range doc.Slots {
		if len(wanted) > 0 && !wanted[s.Name] {
			continue
		}
		fmt.Fprintf(&b, "\n### `%s.html` (%s — %s)\n", s.Name, s.Label, s.RoutePattern)
		if s.Description != "" {
			b.WriteString(s.Description + "\n")
		}
		if len(s.RequiredHooks) > 0 {
			b.WriteString("Required Hooks (must appear in rendered HTML): `" + strings.Join(s.RequiredHooks, "`, `") + "`\n")
		}
		if len(s.SectionTypes) > 0 {
			spec, _ := c.Slot(s.Name)
			items := spec.SectionItemsField
			if items == "" {
				items = "SectionItems"
			}
			b.WriteString("Sections: the workspace chooses and orders its sections. Render them with `{{range ." + items + "}}{{section .}}{{end}}`. " +
				"`{{section .}}` renders your `{{define \"section-<type>\"}}` template when you define one, otherwise the store's default design for that section, " +
				"so restyle only the sections you want. Inside a section template, dot has `.ID`, `.Type`, `.Settings` (map, keys below) and `.Data` (loaded by the store).\n")
			writeSectionTypes(&b, s.SectionTypes)
		} else if len(s.Sections) > 0 {
			field := "Sections"
			if spec, ok := c.Slot(s.Name); ok && spec.SectionsField != "" {
				field = spec.SectionsField
			}
			b.WriteString("Sections: range over `." + field + "` in order and render each by name; handle exactly these names: `" + strings.Join(s.Sections, "`, `") + "`\n")
		}
		b.WriteString("Template Data Fields:\n")
		writeFields(&b, s.Fields, "  ")
	}
	return b.String()
}

func writeFields(b *strings.Builder, fields []FieldSchema, indent string) {
	for _, f := range fields {
		fmt.Fprintf(b, "%s- `.%s` (%s)\n", indent, f.Name, f.Type)
		if len(f.Children) > 0 {
			writeFields(b, f.Children, indent+"  ")
		}
	}
}

func writeSectionTypes(b *strings.Builder, specs []SectionSpec) {
	b.WriteString("Section types:\n")
	for _, sp := range specs {
		fmt.Fprintf(b, "  - `%s` (%s)", sp.Type, sp.Label)
		if sp.Description != "" {
			b.WriteString(": " + sp.Description)
		}
		b.WriteString("\n")
		writeSettingSpecs(b, sp.Settings, "      ")
	}
}

func writeSettingSpecs(b *strings.Builder, fields []SettingSpec, indent string) {
	for _, f := range fields {
		fmt.Fprintf(b, "%s.Settings.%s (%s)", indent, f.Key, f.Kind)
		if f.Label != "" {
			b.WriteString(" " + f.Label)
		}
		b.WriteString("\n")
		if len(f.Fields) > 0 {
			writeSettingSpecs(b, f.Fields, indent+"  ")
		}
	}
}
