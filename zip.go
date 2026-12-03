package themes

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
)

const (
	maxZipArchiveBytes = 5 * 1024 * 1024
	maxZipFileBytes    = 1 * 1024 * 1024
)

// ImportZipResult summarizes per-slot validation and persistence outcomes for a .zip upload.
type ImportZipResult struct {
	ImportedSlots map[string]ValidationResult `json:"imported_slots"`
	AllPassed     bool                        `json:"all_passed"`
	SkippedFiles  []string                    `json:"skipped_files,omitempty"`
}

// ImportZip reads <slot>.html files from zipBytes, validates each against the Contract,
// and upserts them into the theme's DraftVersion.
func ImportZip(ctx context.Context, e *Engine, themeID int64, zipBytes []byte) (*ImportZipResult, error) {
	if e == nil || e.Store() == nil {
		return nil, fmt.Errorf("themes: engine store is not configured")
	}
	if len(zipBytes) > maxZipArchiveBytes {
		return nil, fmt.Errorf("themes: zip archive exceeds %d bytes", maxZipArchiveBytes)
	}
	th, err := e.Store().GetTheme(ctx, themeID)
	if err != nil {
		return nil, err
	}
	ver := th.DraftVersion
	if ver <= 0 {
		ver = 1
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("themes: invalid zip archive: %w", err)
	}

	res := &ImportZipResult{
		ImportedSlots: map[string]ValidationResult{},
		AllPassed:     true,
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if strings.HasPrefix(clean, "..") || strings.HasPrefix(clean, "/") {
			res.SkippedFiles = append(res.SkippedFiles, f.Name)
			continue
		}
		base := path.Base(clean)
		if !strings.HasSuffix(base, ".html") {
			res.SkippedFiles = append(res.SkippedFiles, f.Name)
			continue
		}
		slotName := strings.TrimSuffix(base, ".html")
		if _, ok := e.Contract().Slot(slotName); !ok {
			res.SkippedFiles = append(res.SkippedFiles, f.Name)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(rc, maxZipFileBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if len(raw) > maxZipFileBytes {
			return nil, fmt.Errorf("themes: slot %q exceeds %d bytes", slotName, maxZipFileBytes)
		}

		html := string(raw)
		val := e.Validate(slotName, html, th.Visibility)
		res.ImportedSlots[slotName] = val
		if !val.Passed {
			res.AllPassed = false
		}

		if _, err := e.Store().UpsertSlotTemplate(ctx, ThemeTemplate{
			ThemeID:          th.ID,
			Version:          ver,
			SlotName:         slotName,
			HTMLContent:      html,
			ValidationPassed: val.Passed,
			ValidationErrors: val.Errors,
		}); err != nil {
			return nil, err
		}
	}

	e.InvalidateTheme(th.ID)
	return res, nil
}

// ExportZip packages a theme version's slots (falling back to DefaultFS for unoverridden slots)
// into an in-memory .zip archive.
func ExportZip(ctx context.Context, e *Engine, themeID int64, version int) ([]byte, error) {
	if e == nil {
		return nil, fmt.Errorf("themes: engine is nil")
	}
	slotHTML := map[string]string{}
	for slotName, defPath := range e.Contract().DefaultMap {
		if e.Contract().DefaultFS != nil {
			if raw, err := fs.ReadFile(e.Contract().DefaultFS, defPath); err == nil {
				slotHTML[slotName] = string(raw)
			}
		}
	}
	if themeID > 0 && e.Store() != nil {
		if version <= 0 {
			if th, err := e.Store().GetTheme(ctx, themeID); err == nil && th != nil {
				version = th.ActiveVersion
				if version <= 0 {
					version = th.DraftVersion
				}
			}
		}
		if version > 0 {
			if list, err := e.Store().ListSlotTemplates(ctx, themeID, version); err == nil {
				for _, item := range list {
					slotHTML[item.SlotName] = item.HTMLContent
				}
			}
		}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, slot := range e.Contract().Slots {
		content, ok := slotHTML[slot.Name]
		if !ok {
			continue
		}
		w, err := zw.Create(slot.Name + ".html")
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
