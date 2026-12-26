-- 054: the Inventory app's own settings, form drafts and activity log.
--
-- All three lived on the legacy Go API, which refuses a platform session: a
-- changed setting was gone on reload, "Save as draft" did not save, and the
-- activity log was empty (user decision 2026-12-26, D1). They now live beside
-- the stock records. Additive only, re-runnable.

-- One row per setting. The service accepts only the names it knows; revision
-- counts the saves, so two editors cannot overwrite each other unseen.
CREATE TABLE IF NOT EXISTS wh_app_settings (
    name        TEXT PRIMARY KEY,
    value       JSONB NOT NULL,
    revision    BIGINT NOT NULL DEFAULT 1,
    updated_by  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A form saved part-way by one person; only they see it.
CREATE TABLE IF NOT EXISTS wh_form_drafts (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner             TEXT NOT NULL,
    module            TEXT NOT NULL,
    entity            TEXT NOT NULL,
    source_record_id  TEXT NOT NULL DEFAULT '',
    title             TEXT NOT NULL DEFAULT '',
    data              JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS wh_form_drafts_owner_idx
    ON wh_form_drafts (owner, module, entity, updated_at DESC);

-- What people changed in the app, and saves that failed. Page visits are not
-- kept (D2): they fill the log and hide the changes that matter.
CREATE TABLE IF NOT EXISTS wh_app_activity (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    occurred_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    actor_id      TEXT NOT NULL DEFAULT '',
    actor_name    TEXT NOT NULL DEFAULT '',
    actor_email   TEXT NOT NULL DEFAULT '',
    action        TEXT NOT NULL,
    module        TEXT NOT NULL DEFAULT '',
    entity        TEXT NOT NULL DEFAULT '',
    record_id     TEXT NOT NULL DEFAULT '',
    record_label  TEXT NOT NULL DEFAULT '',
    details       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS wh_app_activity_when_idx ON wh_app_activity (occurred_at DESC);
CREATE INDEX IF NOT EXISTS wh_app_activity_actor_idx ON wh_app_activity (actor_id, occurred_at DESC);
