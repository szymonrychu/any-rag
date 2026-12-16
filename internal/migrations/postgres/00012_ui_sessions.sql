-- +goose Up

-- Browser sessions of the web UI. No tenant: a session exists before a tenant is
-- chosen, so this table is outside the tenant rule and outside backups and
-- tenant purges. Times are unix milliseconds, 0 = none.
CREATE TABLE ui_sessions (
    id          TEXT PRIMARY KEY,
    version     BIGINT NOT NULL,
    data        TEXT NOT NULL,
    refresh_at  BIGINT NOT NULL,
    expires_at  BIGINT NOT NULL,
    ends_at     BIGINT NOT NULL DEFAULT 0,
    lease_until BIGINT NOT NULL DEFAULT 0,
    ended_at    BIGINT NOT NULL DEFAULT 0
);
