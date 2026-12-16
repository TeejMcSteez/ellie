-- Routines: agents a gateway starts on a schedule. A routine's next firing is
-- the first time its schedule names after since.

-- +goose Up
CREATE TABLE routines (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    schedule     TEXT NOT NULL,
    prompt       TEXT NOT NULL,
    agent        TEXT NOT NULL,
    enabled      INTEGER NOT NULL,
    since        INTEGER NOT NULL,
    last_task_id TEXT,              -- the task its last firing started, if any
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

-- +goose Down
DROP TABLE routines;
