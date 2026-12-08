package themes

import (
	"bytes"
	"fmt"
	"html/template"
)

// SectionFuncName is the template function that renders one section:
// {{range .SectionItems}}{{section .}}{{end}}.
const SectionFuncName = "section"

// sectionPartialName is the template a section type renders with:
// {{define "section-hero"}}…{{end}}.
func sectionPartialName(typ string) string { return "section-" + typ }

// withSectionStub returns funcMap plus a placeholder "section" function, so
// templates calling it parse; bindSections replaces it per template set.
func withSectionStub(funcMap template.FuncMap) template.FuncMap {
	out := make(template.FuncMap, len(funcMap)+1)
	for k, v := range funcMap {
		out[k] = v
	}
	if _, ok := out[SectionFuncName]; !ok {
		out[SectionFuncName] = func(any) (template.HTML, error) { return "", nil }
	}
	return out
}

// bindSections makes {{section .}} in t render the "section-<type>"
// template defined in t itself, else the one in fallback (the host's
// default template for the slot), else nothing. A theme can so restyle
// single sections and leave the rest to the default design.
func bindSections(t, fallback *template.Template) {
	if t == nil {
		return
	}
	t.Funcs(template.FuncMap{SectionFuncName: func(v any) (template.HTML, error) {
		sd, ok := asSectionData(v)
		if !ok {
			return "", fmt.Errorf("section: expects a section from .SectionItems, got %T", v)
		}
		name := sectionPartialName(sd.Type)
		target := t.Lookup(name)
		if target == nil && fallback != nil {
			target = fallback.Lookup(name)
		}
		if target == nil {
			return "", nil
		}
		var b bytes.Buffer
		if err := target.Execute(&b, sd); err != nil {
			return "", err
		}
		return template.HTML(b.String()), nil //nolint:gosec // output of an html/template, already escaped
	}})
}

func asSectionData(v any) (SectionData, bool) {
	switch x := v.(type) {
	case SectionData:
		return x, true
	case *SectionData:
		if x != nil {
			return *x, true
		}
	}
	return SectionData{}, false
}

// SectionFuncs returns funcMap plus the "section" function, for hosts that
// parse templates using {{section .}} themselves (for example their own
// fallback copy of a slot's default template). Call BindSections on the
// parsed template before executing it.
func SectionFuncs(funcMap template.FuncMap) template.FuncMap { return withSectionStub(funcMap) }

// BindSections makes {{section .}} in t render t's own "section-<type>"
// templates, else fallback's (nil for none). See SectionFuncs.
func BindSections(t, fallback *template.Template) { bindSections(t, fallback) }
