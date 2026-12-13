package themes

import (
	"context"
	"html/template"
)

// RenderFuncs replaces some of the contract's template funcs for one render,
// for values that depend on the request (prices in the shopper's currency,
// say). Key names the set: renders with the same Key share parsed templates,
// so the same Key must always mean the same funcs. Only names the contract's
// FuncMap already defines are replaced; other names are ignored.
type RenderFuncs struct {
	Key   string
	Funcs template.FuncMap
}

type renderFuncsKey struct{}

// WithRenderFuncs returns ctx carrying rf for Render, RenderToBuffer and
// RenderHTTP (which reads the request's context).
func WithRenderFuncs(ctx context.Context, rf RenderFuncs) context.Context {
	return context.WithValue(ctx, renderFuncsKey{}, rf)
}

func renderFuncsFrom(ctx context.Context) RenderFuncs {
	rf, _ := ctx.Value(renderFuncsKey{}).(RenderFuncs)
	if rf.Key == "" || len(rf.Funcs) == 0 {
		return RenderFuncs{}
	}
	return rf
}

// funcsFor is the contract FuncMap with rf's overrides of contract names.
func (e *Engine) funcsFor(rf RenderFuncs) template.FuncMap {
	base := e.cfg.Contract.FuncMap
	out := make(template.FuncMap, len(base))
	for k, v := range base {
		out[k] = v
		if f, ok := rf.Funcs[k]; ok && f != nil {
			out[k] = f
		}
	}
	return withSectionStub(out)
}

// defaultFor returns the host's default template for slot, parsed with rf's
// funcs (cached per Key), or the one parsed at start-up when rf is empty.
func (e *Engine) defaultFor(slot string, rf RenderFuncs) *template.Template {
	if rf.Key == "" {
		return e.defaults[slot]
	}
	src, ok := e.defaultSrc[slot]
	if !ok {
		return nil
	}
	key := cacheKey{slotName: slot, funcsKey: rf.Key}
	if t := e.getCache(key); t != nil {
		return t
	}
	t, err := template.New(slot).Funcs(e.funcsFor(rf)).Parse(src)
	if err != nil {
		return nil
	}
	bindSections(t, nil)
	e.putCache(key, t)
	return t
}
