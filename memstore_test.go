package themes_test

import (
	"context"

	themes "github.com/hmmdlthf/gofilament-themes"
)

type mcpMemStore struct {
	themes   map[int64]*themes.Theme
	slots    map[string]*themes.ThemeTemplate
	installs map[string]*themes.ThemeInstall
	nextID   int64
}

func newMCPMemStore() *mcpMemStore {
	return &mcpMemStore{
		themes:   map[int64]*themes.Theme{},
		slots:    map[string]*themes.ThemeTemplate{},
		installs: map[string]*themes.ThemeInstall{},
		nextID:   1,
	}
}

func (m *mcpMemStore) ListThemes(_ context.Context, _, _ string, _ themes.ThemeFilter) ([]themes.Theme, int, error) {
	out := make([]themes.Theme, 0, len(m.themes))
	for _, t := range m.themes {
		out = append(out, *t)
	}
	return out, len(out), nil
}
func (m *mcpMemStore) GetTheme(_ context.Context, id int64) (*themes.Theme, error) {
	t, ok := m.themes[id]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return t, nil
}
func (m *mcpMemStore) CreateTheme(_ context.Context, t themes.Theme) (*themes.Theme, error) {
	t.ID = m.nextID
	m.nextID++
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *mcpMemStore) UpdateTheme(_ context.Context, t themes.Theme) (*themes.Theme, error) {
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *mcpMemStore) DeleteTheme(_ context.Context, id int64) error {
	delete(m.themes, id)
	return nil
}
func (m *mcpMemStore) GetSlotTemplate(_ context.Context, id int64, ver int, slot string) (*themes.ThemeTemplate, error) {
	t, ok := m.slots[string(rune(id))+"|"+string(rune(ver))+"|"+slot]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return t, nil
}
func (m *mcpMemStore) ListSlotTemplates(_ context.Context, _ int64, _ int) ([]themes.ThemeTemplate, error) {
	return nil, nil
}
func (m *mcpMemStore) UpsertSlotTemplate(_ context.Context, tpl themes.ThemeTemplate) (*themes.ThemeTemplate, error) {
	m.slots[string(rune(tpl.ThemeID))+"|"+string(rune(tpl.Version))+"|"+tpl.SlotName] = &tpl
	return &tpl, nil
}
func (m *mcpMemStore) PublishTheme(_ context.Context, id int64, sub bool) (*themes.Theme, error) {
	t := m.themes[id]
	t.ActiveVersion = t.DraftVersion
	if sub && t.Visibility == themes.VisibilityPublic {
		t.ModerationStatus = themes.ModerationPendingReview
	}
	return t, nil
}
func (m *mcpMemStore) ModerateTheme(_ context.Context, id int64, st themes.ModerationStatus, notes string) (*themes.Theme, error) {
	t := m.themes[id]
	t.ModerationStatus = st
	t.ModerationNotes = notes
	return t, nil
}
func (m *mcpMemStore) ForkTheme(_ context.Context, _ int64, _, _, _, _ string, _ themes.Visibility) (*themes.Theme, error) {
	return nil, nil
}
func (m *mcpMemStore) GetInstall(_ context.Context, tid string) (*themes.ThemeInstall, error) {
	i, ok := m.installs[tid]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return i, nil
}
func (m *mcpMemStore) SetInstall(_ context.Context, inst themes.ThemeInstall) error {
	m.installs[inst.TenantID] = &inst
	return nil
}
func (m *mcpMemStore) ClearInstall(_ context.Context, tid string) error {
	delete(m.installs, tid)
	return nil
}
