package themes

import (
	"html/template"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A dry-run that outlives its timeout stops at its next write instead of
// running on in the background.
func TestValidateSlotTimeoutStopsDryRun(t *testing.T) {
	var calls atomic.Int32
	funcs := template.FuncMap{"slow": func() string { calls.Add(1); time.Sleep(300 * time.Millisecond); return "x" }}
	items := make([]int, 50)
	res := ValidateSlot(SlotSpec{Name: "s", MockData: items}, funcs, `{{range .}}{{slow}}{{end}}`, VisibilityPublic, nil)
	if res.Passed || !strings.Contains(strings.Join(res.Errors, ";"), "timed out") {
		t.Fatalf("want timeout, got %+v", res)
	}
	time.Sleep(1200 * time.Millisecond)
	if n := calls.Load(); n > 4 {
		t.Fatalf("dry-run kept running after the timeout: %d calls", n)
	}
}

// Panics in template functions come back as validation errors.
func TestValidateSlotFuncPanicIsAnError(t *testing.T) {
	funcs := template.FuncMap{"boom": func() string { var m map[string]int; m["x"] = 1; return "" }}
	res := ValidateSlot(SlotSpec{Name: "s"}, funcs, `{{boom}}`, VisibilityPublic, nil)
	if res.Passed || len(res.Errors) == 0 {
		t.Fatalf("want error, got %+v", res)
	}
}
