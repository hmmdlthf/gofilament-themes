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
	if sectionsField == "" {
		sectionsField = "Sections"
	}
	tpl, err := template.New("check").Funcs(funcMap).Parse(htmlContent)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, t := range tpl.Templates() {
		if t.Tree == nil || t.Tree.Root == nil {
			continue
		}
		walkSections(t.Tree.Root, sectionsField, seen)
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// walkSections looks for range nodes over the sections field.
func walkSections(n parse.Node, field string, seen map[string]bool) {
	switch x := n.(type) {
	case *parse.ListNode:
		if x == nil {
			return
		}
		for _, c := range x.Nodes {
			walkSections(c, field, seen)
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
			collectEq(x.List, elem, true, seen)
		} else {
			walkSections(x.List, field, seen)
		}
		walkSections(x.ElseList, field, seen)
	case *parse.IfNode:
		walkSections(x.List, field, seen)
		walkSections(x.ElseList, field, seen)
	case *parse.WithNode:
		walkSections(x.List, field, seen)
		walkSections(x.ElseList, field, seen)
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

// collectEq records string literals compared with the current section
// element: dot (while dot is still the element) or the range variable.
func collectEq(n parse.Node, elemVar string, dotIsElem bool, seen map[string]bool) {
	switch x := n.(type) {
	case *parse.ListNode:
		if x == nil {
			return
		}
		for _, c := range x.Nodes {
			collectEq(c, elemVar, dotIsElem, seen)
		}
	case *parse.ActionNode:
		collectPipe(x.Pipe, elemVar, dotIsElem, seen)
	case *parse.IfNode:
		collectPipe(x.Pipe, elemVar, dotIsElem, seen)
		collectEq(x.List, elemVar, dotIsElem, seen)
		collectEq(x.ElseList, elemVar, dotIsElem, seen)
	case *parse.WithNode:
		collectPipe(x.Pipe, elemVar, dotIsElem, seen)
		collectEq(x.List, elemVar, false, seen)
		collectEq(x.ElseList, elemVar, dotIsElem, seen)
	case *parse.RangeNode:
		collectPipe(x.Pipe, elemVar, dotIsElem, seen)
		collectEq(x.List, elemVar, false, seen)
		collectEq(x.ElseList, elemVar, dotIsElem, seen)
	}
}

func collectPipe(p *parse.PipeNode, elemVar string, dotIsElem bool, seen map[string]bool) {
	if p == nil {
		return
	}
	for _, cmd := range p.Cmds {
		collectCmd(cmd, elemVar, dotIsElem, seen)
	}
}

func collectCmd(cmd *parse.CommandNode, elemVar string, dotIsElem bool, seen map[string]bool) {
	if cmd == nil || len(cmd.Args) == 0 {
		return
	}
	if id, ok := cmd.Args[0].(*parse.IdentifierNode); ok && id.Ident == "eq" && len(cmd.Args) >= 3 {
		if isElem(cmd.Args[1], elemVar, dotIsElem) {
			for _, a := range cmd.Args[2:] {
				if s, ok := a.(*parse.StringNode); ok {
					seen[s.Text] = true
				}
			}
		}
	}
	// Nested calls such as (or (eq . "a") (eq . "b")).
	for _, a := range cmd.Args {
		if pn, ok := a.(*parse.PipeNode); ok {
			collectPipe(pn, elemVar, dotIsElem, seen)
		}
	}
}

func isElem(n parse.Node, elemVar string, dotIsElem bool) bool {
	switch x := n.(type) {
	case *parse.DotNode:
		return dotIsElem
	case *parse.VariableNode:
		return elemVar != "" && len(x.Ident) == 1 && x.Ident[0] == elemVar
	}
	return false
}

// sectionWarnings compares the section names a template handles with the
// names the slot sends and returns one warning per unknown or renamed name.
func sectionWarnings(slot SlotSpec, funcMap template.FuncMap, htmlContent string) []string {
	if len(slot.Sections) == 0 {
		return nil
	}
	known := map[string]bool{}
	for _, s := range slot.Sections {
		known[s] = true
	}
	var out []string
	for _, name := range SectionNamesUsed(htmlContent, slot.SectionsField, funcMap) {
		if known[name] {
			continue
		}
		if cur, ok := slot.SectionAliases[name]; ok {
			out = append(out, fmt.Sprintf("section %q is not a section name for slot %q; use %q", name, slot.Name, cur))
			continue
		}
		out = append(out, fmt.Sprintf("section %q is never sent to slot %q, so that part never shows; known sections: %s",
			name, slot.Name, strings.Join(slot.Sections, ", ")))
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
