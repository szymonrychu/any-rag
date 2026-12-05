-- +goose Up
-- Each feed row keeps the content hash it wrote and the one it replaced, so a
-- push can name every version the receiver may still hold (conflict check).
ALTER TABLE changes ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE changes ADD COLUMN parent_hash TEXT NOT NULL DEFAULT '';
-- The highest feed seq the tombstone GC removed: an older cursor gets 410.
ALTER TABLE collections ADD COLUMN gc_seq INTEGER NOT NULL DEFAULT 0;
