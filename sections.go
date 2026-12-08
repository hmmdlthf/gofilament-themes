package themes

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
	"text/template/parse"
)

// SectionNamesUsed returns the section names a slot template compares
// against while ranging over the slot's section list (the field named by
// sectionsField, usually "Sections"): the string literals in
// `{{if eq . "hero"}}` or `{{if eq $sec "hero"}}` inside
// `{{range .Sections}}` / `{{range $sec := .Sections}}`. It returns nil
// when the template does not parse or never ranges over the field.
func SectionNamesUsed(htmlContent, sectionsField string, funcMap template.FuncMap) []string {
	return sectionNamesUsed(htmlContent, sectionsField, "", funcMap)
}

// sectionNamesUsed also looks at `{{range .SectionItems}}` loops, where
// a section's name is compared as `eq .Type "hero"` or `eq $s.Type "hero"`.
func sectionNamesUsed(htmlContent, sectionsField, itemsField string, funcMap template.FuncMap) []string {
	if sectionsField == "" {
		sectionsField = "Sections"
	}
	if itemsField == "" {
		itemsField = "SectionItems"
	}
	tpl, err := template.New("check").Funcs(withSectionStub(funcMap)).Parse(htmlContent)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, t := range tpl.Templates() {
		if t.Tree == nil || t.Tree.Root == nil {
			continue
		}
		walkSections(t.Tree.Root, sectionsField, "", seen)
		walkSections(t.Tree.Root, itemsField, "Type", seen)
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// walkSections looks for range nodes over field. With elemField set
// ("Type"), the name is that field of the element, not the element itself.
func walkSections(n parse.Node, field, elemField string, seen map[string]bool) {
	switch x := n.(type) {
	case *parse.ListNode:
		if x == nil {
			return
		}
		for _, c := range x.Nodes {
			walkSections(c, field, elemField, seen)
		}
	case *parse.RangeNode:
		if rangesOver(x.Pipe, field) {
			var vars []string
			for _, d := range x.Pipe.Decl {
				vars = append(vars, d.Ident[0])
			}
			// With `range $i, $s := ...` the element is the last variable.
			elem := ""
			if len(vars) > 0 {
				elem = vars[len(vars)-1]
			}
			c := eqCollector{elemVar: elem, elemField: elemField, seen: seen}
			c.collect(x.List, true)
		} else {
			walkSections(x.List, field, elemField, seen)
		}
		walkSections(x.ElseList, field, elemField, seen)
	case *parse.IfNode:
		walkSections(x.List, field, elemField, seen)
		walkSections(x.ElseList, field, elemField, seen)
	case *parse.WithNode:
		walkSections(x.List, field, elemField, seen)
		walkSections(x.ElseList, field, elemField, seen)
	}
}

// rangesOver reports whether pipe is `.Field` or `$.Field`.
func rangesOver(p *parse.PipeNode, field string) bool {
	if p == nil || len(p.Cmds) != 1 || len(p.Cmds[0].Args) != 1 {
		return false
	}
	switch a := p.Cmds[0].Args[0].(type) {
	case *parse.FieldNode:
		return len(a.Ident) == 1 && a.Ident[0] == field
	case *parse.VariableNode:
		return len(a.Ident) == 2 && a.Ident[0] == "$" && a.Ident[1] == field
	}
	return false
}

// eqCollector records string literals compared with the current section
// element: dot (while dot is still the element) or the range variable, or
// their elemField when set.
type eqCollector struct {
	elemVar   string
	elemField string
	seen      map[string]bool
}

func (c eqCollector) collect(n parse.Node, dotIsElem bool) {
	switch x := n.(type) {
	case *parse.ListNode:
		if x == nil {
			return
		}
		for _, n := range x.Nodes {
			c.collect(n, dotIsElem)
		}
	case *parse.ActionNode:
		c.pipe(x.Pipe, dotIsElem)
	case *parse.IfNode:
		c.pipe(x.Pipe, dotIsElem)
		c.collect(x.List, dotIsElem)
		c.collect(x.ElseList, dotIsElem)
	case *parse.WithNode:
		c.pipe(x.Pipe, dotIsElem)
		c.collect(x.List, false)
		c.collect(x.ElseList, dotIsElem)
	case *parse.RangeNode:
		c.pipe(x.Pipe, dotIsElem)
		c.collect(x.List, false)
		c.collect(x.ElseList, dotIsElem)
	}
}

func (c eqCollector) pipe(p *parse.PipeNode, dotIsElem bool) {
	if p == nil {
		return
	}
	for _, cmd := range p.Cmds {
		c.cmd(cmd, dotIsElem)
	}
}

func (c eqCollector) cmd(cmd *parse.CommandNode, dotIsElem bool) {
	if cmd == nil || len(cmd.Args) == 0 {
		return
	}
	if id, ok := cmd.Args[0].(*parse.IdentifierNode); ok && id.Ident == "eq" && len(cmd.Args) >= 3 {
		if c.isElem(cmd.Args[1], dotIsElem) {
			for _, a := range cmd.Args[2:] {
				if s, ok := a.(*parse.StringNode); ok {
					c.seen[s.Text] = true
				}
			}
		}
	}
	// Nested calls such as (or (eq . "a") (eq . "b")).
	for _, a := range cmd.Args {
		if pn, ok := a.(*parse.PipeNode); ok {
			c.pipe(pn, dotIsElem)
		}
	}
}

func (c eqCollector) isElem(n parse.Node, dotIsElem bool) bool {
	switch x := n.(type) {
	case *parse.DotNode:
		return dotIsElem && c.elemField == ""
	case *parse.FieldNode:
		return dotIsElem && c.elemField != "" && len(x.Ident) == 1 && x.Ident[0] == c.elemField
	case *parse.VariableNode:
		if c.elemVar == "" || x.Ident[0] != c.elemVar {
			return false
		}
		if c.elemField == "" {
			return len(x.Ident) == 1
		}
		return len(x.Ident) == 2 && x.Ident[1] == c.elemField
	}
	return false
}

// sectionWarnings compares the section names a template handles with the
// names the slot sends and returns one warning per unknown or renamed name.
func sectionWarnings(slot SlotSpec, funcMap template.FuncMap, htmlContent string) []string {
	names := slot.SectionNames()
	if len(names) == 0 {
		return nil
	}
	known := map[string]bool{}
	for _, s := range names {
		known[s] = true
	}
	var out []string
	for _, name := range sectionNamesUsed(htmlContent, slot.SectionsField, slot.SectionItemsField, funcMap) {
		if known[name] {
			continue
		}
		if cur, ok := slot.SectionAliases[name]; ok {
			out = append(out, fmt.Sprintf("section %q is not a section name for slot %q; use %q", name, slot.Name, cur))
			continue
		}
		out = append(out, fmt.Sprintf("section %q is never sent to slot %q, so that part never shows; known sections: %s",
			name, slot.Name, strings.Join(names, ", ")))
	}
	return out
}

// WithSectionAliases returns sections with each section's aliases (old or
// commonly guessed names) added right after its real name, so templates
// that compare against an alias keep matching. Hosts pass the result as the slot's section list.
func WithSectionAliases(sections []string, aliases map[string]string) []string {
	if len(aliases) == 0 {
		return sections
	}
	olds := map[string][]string{}
	for old, cur := range aliases {
		olds[cur] = append(olds[cur], old)
	}
	out := make([]string, 0, len(sections)+len(aliases))
	for _, s := range sections {
		out = append(out, s)
		names := olds[s]
		sort.Strings(names)
		out = append(out, names...)
	}
	return out
}
