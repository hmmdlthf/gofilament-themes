package themes

import (
	"context"
	"fmt"
	"sort"
)

// SlotCheck is the result of re-checking one stored slot template against
// the host's current contract.
type SlotCheck struct {
	Slot     string   `json:"slot"`
	Passed   bool     `json:"passed"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// ThemeCheck reports whether a stored theme version still fits the host's
// current contract. A slot that no longer passes is rendered with the host's
// default template instead; warnings (such as section names the host no
// longer sends) mean parts of the theme silently stay empty.
type ThemeCheck struct {
	ThemeID int64       `json:"theme_id"`
	Version int         `json:"version"`
	OK      bool        `json:"ok"`
	Slots   []SlotCheck `json:"slots"`
}

// Issues returns the number of slots with errors or warnings.
func (c ThemeCheck) Issues() int {
	n := 0
	for _, s := range c.Slots {
		if !s.Passed || len(s.Warnings) > 0 {
			n++
		}
	}
	return n
}

// Summary is a short human-readable line for lists and AI tools.
func (c ThemeCheck) Summary() string {
	if len(c.Slots) == 0 {
		return "no templates of its own: uses the store's default design"
	}
	var failed, warned int
	for _, s := range c.Slots {
		switch {
		case !s.Passed:
			failed++
		case len(s.Warnings) > 0:
			warned++
		}
	}
	switch {
	case failed > 0 && warned > 0:
		return fmt.Sprintf("%d slot(s) fail and %d have warnings against the current storefront", failed, warned)
	case failed > 0:
		return fmt.Sprintf("%d slot(s) fail against the current storefront and show the default design", failed)
	case warned > 0:
		return fmt.Sprintf("%d slot(s) have warnings against the current storefront", warned)
	}
	return "compatible"
}

// CheckTheme re-validates every slot template of a theme version against
// the current contract. version <= 0 checks the active version (or the
// draft when nothing is published yet).
func (e *Engine) CheckTheme(ctx context.Context, themeID int64, version int) (ThemeCheck, error) {
	if e.cfg.Store == nil {
		return ThemeCheck{}, fmt.Errorf("themes: no store configured")
	}
	th, err := e.cfg.Store.GetTheme(ctx, themeID)
	if err != nil {
		return ThemeCheck{}, err
	}
	if version <= 0 {
		version = th.ActiveVersion
	}
	if version <= 0 {
		version = th.DraftVersion
	}
	tpls, err := e.cfg.Store.ListSlotTemplates(ctx, themeID, version)
	if err != nil {
		return ThemeCheck{}, err
	}
	out := ThemeCheck{ThemeID: themeID, Version: version, OK: true}
	for _, t := range tpls {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		res := e.Validate(t.SlotName, t.HTMLContent, th.Visibility)
		out.Slots = append(out.Slots, SlotCheck{Slot: t.SlotName, Passed: res.Passed, Errors: res.Errors, Warnings: res.Warnings})
		if !res.Passed || len(res.Warnings) > 0 {
			out.OK = false
		}
	}
	sort.Slice(out.Slots, func(i, j int) bool { return out.Slots[i].Slot < out.Slots[j].Slot })
	return out, nil
}
