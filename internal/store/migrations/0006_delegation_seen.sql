-- When a delegated task last changed, by the clock of the gateway that runs
-- it, so that a late report of an older change cannot undo a newer one.
-- 0 means not known, as for delegations recorded before this column.

-- +goose Up
ALTER TABLE delegations ADD COLUMN seen_at INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE delegations DROP COLUMN seen_at;
