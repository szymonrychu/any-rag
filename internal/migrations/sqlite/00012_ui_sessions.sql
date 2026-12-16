-- +goose Up

-- Browser sessions of the web UI. No tenant: a session exists before a tenant is
-- chosen, so this table is outside the tenant rule and outside backups and
-- tenant purges. Times are unix milliseconds, 0 = none.
CREATE TABLE ui_sessions (
    id          TEXT PRIMARY KEY,
    version     INTEGER NOT NULL,
    data        TEXT NOT NULL,
    refresh_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    ends_at     INTEGER NOT NULL DEFAULT 0,
    lease_until INTEGER NOT NULL DEFAULT 0,
    ended_at    INTEGER NOT NULL DEFAULT 0
);
