package themes

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxDryRunOutputBytes = 512 * 1024
	dryRunTimeout        = 500 * time.Millisecond
)

// ValidationResult reports syntax, dry-run, contract-hook, and security scan outcomes.
type ValidationResult struct {
	Passed   bool     `json:"passed"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type limitedWriter struct {
	buf bytes.Buffer
	max int
	hit bool
	// stop makes every later Write fail, so a dry-run that outlived its
	// timeout stops at its next output instead of running on.
	stop atomic.Bool
}

var errDryRunStopped = errors.New("dry-run stopped")

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.stop.Load() {
		return 0, errDryRunStopped
	}
	if w.buf.Len()+len(p) > w.max {
		w.hit = true
		return 0, fmt.Errorf("rendered output exceeded %d bytes", w.max)
	}
	return w.buf.Write(p)
}

var (
	reScriptTag   = regexp.MustCompile(`(?is)<script\b([^>]*)>`)
	reScriptSrc   = regexp.MustCompile(`(?is)\bsrc\s*=\s*["']([^"']+)["']`)
	reFormAction  = regexp.MustCompile(`(?is)<form\b[^>]*\baction\s*=\s*["']([^"']+)["']`)
	reDangerousJS = []struct {
		pattern *regexp.Regexp
		message string
	}{
		{regexp.MustCompile(`(?i)\beval\s*\(`), "uses eval() which is disallowed in public themes"},
		{regexp.MustCompile(`(?i)\bnew\s+Function\s*\(`), "uses new Function() which is disallowed in public themes"},
		{regexp.MustCompile(`(?i)\bdocument\.cookie\b`), "accesses document.cookie which is disallowed in public themes"},
	}
)

// ValidateSlot runs the 4-stage validation pipeline on a candidate HTML template.
func ValidateSlot(slot SlotSpec, funcMap template.FuncMap, htmlContent string, visibility Visibility, allowedScriptHosts []string) ValidationResult {
	return validateSlot(slot, funcMap, htmlContent, visibility, allowedScriptHosts, nil)
}

// validateSlot is ValidateSlot with the host's default template for the
// slot, whose section partials {{section .}} falls back to in the dry run.
func validateSlot(slot SlotSpec, funcMap template.FuncMap, htmlContent string, visibility Visibility, allowedScriptHosts []string, fallback *template.Template) ValidationResult {
	res := ValidationResult{Passed: true}
	if strings.TrimSpace(htmlContent) == "" {
		res.Passed = false
		res.Errors = append(res.Errors, "template html_content must not be empty")
		return res
	}

	// Stage 1: Syntax & allowlisted FuncMap parse.
	tpl, err := template.New(slot.Name).Funcs(withSectionStub(funcMap)).Parse(htmlContent)
	if err != nil {
		res.Passed = false
		res.Errors = append(res.Errors, fmt.Sprintf("template syntax error: %v", err))
		return res
	}
	bindSections(tpl, fallback)

	// Stage 2: Sandboxed dry-run execution with size cap & timeout.
	lw := &limitedWriter{max: maxDryRunOutputBytes}
	execDone := make(chan error, 1)
	go func() {
		// A panic here would take the whole process down (it is not the
		// request goroutine, so no recovery middleware sees it).
		defer func() {
			if r := recover(); r != nil {
				execDone <- fmt.Errorf("template panicked with mock data: %v", r)
			}
		}()
		execDone <- tpl.Execute(lw, slot.MockData)
	}()

	timer := time.NewTimer(dryRunTimeout)
	defer timer.Stop()
	select {
	case execErr := <-execDone:
		if execErr != nil {
			res.Passed = false
			res.Errors = append(res.Errors, fmt.Sprintf("template execution error with mock data: %v", execErr))
			return res
		}
	case <-timer.C:
		lw.stop.Store(true)
		res.Passed = false
		res.Errors = append(res.Errors, fmt.Sprintf("template execution timed out after %s", dryRunTimeout))
		return res
	}

	rendered := lw.buf.String()

	// Stage 3: Contract hook linter.
	for _, hook := range slot.RequiredHooks {
		if hook != "" && !strings.Contains(rendered, hook) {
			res.Passed = false
			res.Errors = append(res.Errors, fmt.Sprintf("missing required contract hook %q in rendered HTML for slot %q", hook, slot.Name))
		}
	}

	// Stage 4: Static security scanner.
	isPublic := visibility == VisibilityPublic
	addFinding := func(msg string, alwaysError bool) {
		if alwaysError || isPublic {
			res.Passed = false
			res.Errors = append(res.Errors, msg)
		} else {
			res.Warnings = append(res.Warnings, msg)
		}
	}

	for _, m := range reScriptTag.FindAllStringSubmatch(htmlContent, -1) {
		attrs := m[1]
		if !slot.AllowJS {
			addFinding(fmt.Sprintf("slot %q does not allow <script> tags", slot.Name), true)
			break
		}
		if sm := reScriptSrc.FindStringSubmatch(attrs); len(sm) == 2 {
			src := strings.TrimSpace(sm[1])
			if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "//") {
				if !hostAllowed(src, allowedScriptHosts) {
					addFinding(fmt.Sprintf("external script %q is not in AllowedScriptHosts", src), false)
				}
			}
		}
	}

	for _, fm := range reFormAction.FindAllStringSubmatch(htmlContent, -1) {
		act := strings.TrimSpace(fm[1])
		if strings.HasPrefix(act, "http://") || strings.HasPrefix(act, "https://") || strings.HasPrefix(act, "//") {
			addFinding(fmt.Sprintf("off-origin form action %q is disallowed; use relative paths", act), false)
		}
	}

	for _, rule := range reDangerousJS {
		if rule.pattern.MatchString(htmlContent) {
			addFinding(rule.message, false)
		}
	}

	// Stage 5: section names the host never sends (warnings only).
	res.Warnings = append(res.Warnings, sectionWarnings(slot, funcMap, htmlContent)...)

	return res
}

func hostAllowed(rawURL string, allowed []string) bool {
	if strings.HasPrefix(rawURL, "//") {
		rawURL = "https:" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, a := range allowed {
		if strings.ToLower(strings.TrimSpace(a)) == h {
			return true
		}
	}
	return false
}
