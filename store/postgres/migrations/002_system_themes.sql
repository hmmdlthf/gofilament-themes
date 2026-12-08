-- gofilament-themes v0.7: platform starter themes and theme defaults.
--
-- is_system: a starter theme created by the platform's seeder (no owner,
-- public, approved). Workspaces see it in the gallery and install or copy
-- it, but cannot change it (the write policy needs an owner).
-- category: gallery grouping ("Fashion", "Grocery"…).
-- defaults: design tokens, extra CSS and sections applied on install.

ALTER TABLE public.storefront_themes
    ADD COLUMN IF NOT EXISTS is_system BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS category VARCHAR(60) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS defaults JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE UNIQUE INDEX IF NOT EXISTS idx_storefront_themes_system_slug
    ON public.storefront_themes (slug) WHERE is_system;
