-- The gateway's notes document: one row, read into agents' system prompts
-- and replaced as a whole when an agent or a person edits it.

-- +goose Up
CREATE TABLE memory (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    text       TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

-- +goose Down
DROP TABLE memory;
