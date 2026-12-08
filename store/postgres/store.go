package postgres

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

//go:embed migrations/*.sql
var MigrationsFS embed.FS

// Migrate applies the embedded PostgreSQL schema and RLS policies.
func Migrate(ctx context.Context, db *sql.DB) error {
	for _, name := range []string{"migrations/001_themes.sql", "migrations/002_system_themes.sql"} {
		raw, err := MigrationsFS.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// Store implements themes.ThemeStore backed by PostgreSQL (*sql.DB).
type Store struct {
	db *sql.DB
}

// NewStore creates a PostgreSQL ThemeStore using an existing *sql.DB pool.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

func (s *Store) ListThemes(ctx context.Context, tenantID, partnerID string, filter themes.ThemeFilter) ([]themes.Theme, int, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	var where []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	switch filter.Scope {
	case "mine":
		where = append(where, "owner_tenant_id = "+addArg(tenantID)+"::uuid")
	case "moderation":
		where = append(where, "visibility = 'public' AND moderation_status = 'pending_review'")
	default: // "library" or empty
		if partnerID != "" {
			p1 := addArg(partnerID)
			where = append(where, "((visibility = 'public' AND moderation_status = 'approved') OR (visibility = 'partner' AND owner_partner_id = "+p1+"))")
		} else {
			where = append(where, "(visibility = 'public' AND moderation_status = 'approved')")
		}
	}

	if c := strings.TrimSpace(filter.Category); c != "" {
		where = append(where, "category = "+addArg(c))
	}
	if q := strings.TrimSpace(filter.Search); q != "" {
		p := addArg("%" + strings.ToLower(q) + "%")
		where = append(where, "(lower(name) LIKE "+p+" OR lower(description) LIKE "+p+")")
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM public.storefront_themes"+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limP := addArg(limit)
	offP := addArg(offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		       preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		       is_paid_private, active_version, draft_version, forked_from_id, install_count,
		       created_at, updated_at, is_system, category, defaults
		FROM public.storefront_themes`+whereSQL+`
		ORDER BY is_system DESC, install_count DESC, id DESC
		LIMIT `+limP+` OFFSET `+offP, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []themes.Theme
	for rows.Next() {
		th, err := scanTheme(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, th)
	}
	return out, total, rows.Err()
}

func (s *Store) GetTheme(ctx context.Context, themeID int64) (*themes.Theme, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		       preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		       is_paid_private, active_version, draft_version, forked_from_id, install_count,
		       created_at, updated_at, is_system, category, defaults
		FROM public.storefront_themes
		WHERE id = $1`, themeID)
	th, err := scanTheme(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &th, nil
}

func (s *Store) CreateTheme(ctx context.Context, t themes.Theme) (*themes.Theme, error) {
	if t.ContractVersion == "" {
		t.ContractVersion = "v1"
	}
	if t.Visibility == "" {
		t.Visibility = themes.VisibilityPublic
	}
	if t.ModerationStatus == "" {
		t.ModerationStatus = themes.ModerationDraft
	}
	if t.DraftVersion <= 0 {
		t.DraftVersion = 1
	}
	if t.Slug == "" {
		t.Slug = slugify(t.Name)
	}
	now := time.Now().UTC()
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO public.storefront_themes (
			owner_tenant_id, owner_partner_id, author_name, name, slug, description,
			preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
			is_paid_private, active_version, draft_version, forked_from_id, install_count,
			created_at, updated_at, is_system, category, defaults
		) VALUES (
			$1::uuid, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16,
			$17, $17, $18, $19, $20::jsonb
		)
		RETURNING id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		          preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		          is_paid_private, active_version, draft_version, forked_from_id, install_count,
		          created_at, updated_at, is_system, category, defaults`,
		t.OwnerTenantID, t.OwnerPartnerID, t.AuthorName, t.Name, t.Slug, t.Description,
		t.PreviewImageURL, t.ContractVersion, string(t.Visibility), string(t.ModerationStatus), t.ModerationNotes,
		t.IsPaidPrivate, t.ActiveVersion, t.DraftVersion, t.ForkedFromID, t.InstallCount,
		now, t.IsSystem, t.Category, defaultsJSON(t.Defaults),
	)
	out, err := scanTheme(row)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateTheme(ctx context.Context, t themes.Theme) (*themes.Theme, error) {
	now := time.Now().UTC()
	row := s.db.QueryRowContext(ctx, `
		UPDATE public.storefront_themes
		SET name = $2,
		    slug = $3,
		    description = $4,
		    preview_image_url = $5,
		    visibility = $6,
		    is_paid_private = $7,
		    updated_at = $8,
		    category = $9,
		    defaults = $10::jsonb
		WHERE id = $1
		RETURNING id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		          preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		          is_paid_private, active_version, draft_version, forked_from_id, install_count,
		          created_at, updated_at, is_system, category, defaults`,
		t.ID, t.Name, t.Slug, t.Description, t.PreviewImageURL, string(t.Visibility), t.IsPaidPrivate, now,
		t.Category, defaultsJSON(t.Defaults),
	)
	out, err := scanTheme(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteTheme(ctx context.Context, themeID int64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM public.storefront_themes WHERE id = $1", themeID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return themes.ErrNotFound
	}
	return nil
}

func (s *Store) GetSlotTemplate(ctx context.Context, themeID int64, version int, slotName string) (*themes.ThemeTemplate, error) {
	var out themes.ThemeTemplate
	var errsRaw []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, theme_id, version, slot_name, html_content, validation_passed, validation_errors, created_at
		FROM public.storefront_theme_templates
		WHERE theme_id = $1 AND version = $2 AND slot_name = $3`,
		themeID, version, slotName,
	).Scan(&out.ID, &out.ThemeID, &out.Version, &out.SlotName, &out.HTMLContent, &out.ValidationPassed, &errsRaw, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(errsRaw, &out.ValidationErrors)
	return &out, nil
}

func (s *Store) ListSlotTemplates(ctx context.Context, themeID int64, version int) ([]themes.ThemeTemplate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, theme_id, version, slot_name, html_content, validation_passed, validation_errors, created_at
		FROM public.storefront_theme_templates
		WHERE theme_id = $1 AND version = $2
		ORDER BY slot_name ASC`,
		themeID, version,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []themes.ThemeTemplate
	for rows.Next() {
		var item themes.ThemeTemplate
		var errsRaw []byte
		if err := rows.Scan(&item.ID, &item.ThemeID, &item.Version, &item.SlotName, &item.HTMLContent, &item.ValidationPassed, &errsRaw, &item.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(errsRaw, &item.ValidationErrors)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) UpsertSlotTemplate(ctx context.Context, tpl themes.ThemeTemplate) (*themes.ThemeTemplate, error) {
	errsJSON, _ := json.Marshal(tpl.ValidationErrors)
	if len(errsJSON) == 0 {
		errsJSON = []byte("[]")
	}
	var out themes.ThemeTemplate
	var errsRaw []byte
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO public.storefront_theme_templates (
			theme_id, version, slot_name, html_content, validation_passed, validation_errors, created_at
		) VALUES ($1, $2, $3, $4, $5, $6::jsonb, NOW())
		ON CONFLICT (theme_id, version, slot_name) DO UPDATE SET
			html_content = EXCLUDED.html_content,
			validation_passed = EXCLUDED.validation_passed,
			validation_errors = EXCLUDED.validation_errors
		RETURNING id, theme_id, version, slot_name, html_content, validation_passed, validation_errors, created_at`,
		tpl.ThemeID, tpl.Version, tpl.SlotName, tpl.HTMLContent, tpl.ValidationPassed, string(errsJSON),
	).Scan(&out.ID, &out.ThemeID, &out.Version, &out.SlotName, &out.HTMLContent, &out.ValidationPassed, &errsRaw, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(errsRaw, &out.ValidationErrors)
	return &out, nil
}

func (s *Store) PublishTheme(ctx context.Context, themeID int64, submitPublic bool) (*themes.Theme, error) {
	th, err := s.GetTheme(ctx, themeID)
	if err != nil {
		return nil, err
	}
	nextStatus := th.ModerationStatus
	if submitPublic && th.Visibility == themes.VisibilityPublic {
		nextStatus = themes.ModerationPendingReview
	}
	row := s.db.QueryRowContext(ctx, `
		UPDATE public.storefront_themes
		SET active_version = draft_version,
		    moderation_status = $2,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		          preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		          is_paid_private, active_version, draft_version, forked_from_id, install_count,
		          created_at, updated_at, is_system, category, defaults`,
		themeID, string(nextStatus),
	)
	out, err := scanTheme(row)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ModerateTheme(ctx context.Context, themeID int64, status themes.ModerationStatus, notes string) (*themes.Theme, error) {
	row := s.db.QueryRowContext(ctx, `
		UPDATE public.storefront_themes
		SET moderation_status = $2,
		    moderation_notes = $3,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		          preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		          is_paid_private, active_version, draft_version, forked_from_id, install_count,
		          created_at, updated_at, is_system, category, defaults`,
		themeID, string(status), notes,
	)
	out, err := scanTheme(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ForkTheme(ctx context.Context, sourceThemeID int64, newOwnerTenantID, newOwnerPartnerID, authorName, newName string, vis themes.Visibility) (*themes.Theme, error) {
	src, err := s.GetTheme(ctx, sourceThemeID)
	if err != nil {
		return nil, err
	}
	ver := src.ActiveVersion
	if ver <= 0 {
		ver = src.DraftVersion
	}
	slots, err := s.ListSlotTemplates(ctx, sourceThemeID, ver)
	if err != nil {
		return nil, err
	}
	if newName == "" {
		newName = src.Name + " (Fork)"
	}
	var ownerT *string
	if newOwnerTenantID != "" {
		ownerT = &newOwnerTenantID
	}
	var ownerP *string
	if newOwnerPartnerID != "" {
		ownerP = &newOwnerPartnerID
	}
	forked, err := s.CreateTheme(ctx, themes.Theme{
		OwnerTenantID:    ownerT,
		OwnerPartnerID:   ownerP,
		AuthorName:       authorName,
		Name:             newName,
		Slug:             slugify(newName),
		Description:      src.Description,
		ContractVersion:  src.ContractVersion,
		Visibility:       vis,
		ModerationStatus: themes.ModerationDraft,
		IsPaidPrivate:    vis != themes.VisibilityPublic,
		DraftVersion:     1,
		ForkedFromID:     &sourceThemeID,
		PreviewImageURL:  src.PreviewImageURL,
		Category:         src.Category,
		Defaults:         src.Defaults,
	})
	if err != nil {
		return nil, err
	}
	for _, sl := range slots {
		sl.ThemeID = forked.ID
		sl.Version = 1
		if _, err := s.UpsertSlotTemplate(ctx, sl); err != nil {
			return nil, err
		}
	}
	return forked, nil
}

func (s *Store) GetInstall(ctx context.Context, tenantID string) (*themes.ThemeInstall, error) {
	var out themes.ThemeInstall
	var cssRaw []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT tenant_id::text, theme_id, pinned_version, custom_css_vars, updated_at
		FROM public.storefront_theme_installs
		WHERE tenant_id = $1::uuid`,
		tenantID,
	).Scan(&out.TenantID, &out.ThemeID, &out.PinnedVersion, &cssRaw, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(cssRaw, &out.CustomCSSVars)
	return &out, nil
}

func (s *Store) SetInstall(ctx context.Context, install themes.ThemeInstall) error {
	cssJSON, _ := json.Marshal(install.CustomCSSVars)
	if len(cssJSON) == 0 {
		cssJSON = []byte("{}")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO public.storefront_theme_installs (tenant_id, theme_id, pinned_version, custom_css_vars, updated_at)
		VALUES ($1::uuid, $2, $3, $4::jsonb, NOW())
		ON CONFLICT (tenant_id) DO UPDATE SET
			theme_id = EXCLUDED.theme_id,
			pinned_version = EXCLUDED.pinned_version,
			custom_css_vars = EXCLUDED.custom_css_vars,
			updated_at = NOW()`,
		install.TenantID, install.ThemeID, install.PinnedVersion, string(cssJSON),
	)
	if err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx, "UPDATE public.storefront_themes SET install_count = install_count + 1 WHERE id = $1", install.ThemeID)
	return nil
}

func (s *Store) ClearInstall(ctx context.Context, tenantID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM public.storefront_theme_installs WHERE tenant_id = $1::uuid", tenantID)
	return err
}

type scanner interface {
	Scan(dest ...any) error
}

func scanTheme(r scanner) (themes.Theme, error) {
	var th themes.Theme
	var ownerT, ownerP sql.NullString
	var forked sql.NullInt64
	var vis, mod string
	var defaults []byte
	err := r.Scan(
		&th.ID, &ownerT, &ownerP, &th.AuthorName, &th.Name, &th.Slug, &th.Description,
		&th.PreviewImageURL, &th.ContractVersion, &vis, &mod, &th.ModerationNotes,
		&th.IsPaidPrivate, &th.ActiveVersion, &th.DraftVersion, &forked, &th.InstallCount,
		&th.CreatedAt, &th.UpdatedAt, &th.IsSystem, &th.Category, &defaults,
	)
	if err == nil && len(defaults) > 0 {
		_ = json.Unmarshal(defaults, &th.Defaults)
	}
	if err != nil {
		return th, err
	}
	if ownerT.Valid {
		th.OwnerTenantID = &ownerT.String
	}
	if ownerP.Valid {
		th.OwnerPartnerID = &ownerP.String
	}
	if forked.Valid {
		th.ForkedFromID = &forked.Int64
	}
	th.Visibility = themes.Visibility(vis)
	th.ModerationStatus = themes.ModerationStatus(mod)
	return th, nil
}

func defaultsJSON(d themes.ThemeDefaults) string {
	b, err := json.Marshal(d)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// FindSystemTheme returns the platform starter theme with slug.
func (s *Store) FindSystemTheme(ctx context.Context, slug string) (*themes.Theme, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, owner_tenant_id::text, owner_partner_id, author_name, name, slug, description,
		       preview_image_url, contract_version, visibility, moderation_status, moderation_notes,
		       is_paid_private, active_version, draft_version, forked_from_id, install_count,
		       created_at, updated_at, is_system, category, defaults
		FROM public.storefront_themes
		WHERE is_system AND owner_tenant_id IS NULL AND slug = $1
		ORDER BY id LIMIT 1`, slug)
	th, err := scanTheme(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &th, nil
}

// SetActiveVersion points a theme at a version (system theme updates).
func (s *Store) SetActiveVersion(ctx context.Context, themeID int64, version int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE public.storefront_themes
		SET active_version = $2, draft_version = $2, updated_at = NOW() WHERE id = $1`, themeID, version)
	return err
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "theme"
	}
	return out
}
