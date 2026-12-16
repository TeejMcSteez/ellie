-- Conversations, tasks and the transcripts of their runs.
-- Times are Unix milliseconds in UTC.

-- +goose Up
CREATE TABLE threads (
    id              TEXT PRIMARY KEY,
    title           TEXT NOT NULL,
    root_message_id TEXT,              -- the message the thread hangs off, if any
    created_at      INTEGER NOT NULL
);

CREATE TABLE messages (
    id         TEXT PRIMARY KEY,
    thread_id  TEXT REFERENCES threads (id), -- NULL for the main conversation
    author     TEXT NOT NULL,
    text       TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

-- Messages are listed per thread in insertion (rowid) order.
CREATE INDEX messages_by_thread ON messages (thread_id);

CREATE TABLE tasks (
    id         TEXT PRIMARY KEY,
    title      TEXT NOT NULL,
    brief      TEXT NOT NULL,
    agent      TEXT NOT NULL,
    thread_id  TEXT NOT NULL REFERENCES threads (id),
    state      TEXT NOT NULL,
    report     TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE INDEX tasks_by_state ON tasks (state);

CREATE TABLE task_steps (
    task_id  TEXT NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    text     TEXT NOT NULL,
    done     INTEGER NOT NULL,
    PRIMARY KEY (task_id, position)
);

-- One row per provider message in a task's run, kept as JSON so that the
-- store needs no knowledge of provider types.
CREATE TABLE transcript_entries (
    task_id    TEXT NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    seq        INTEGER NOT NULL,
    data       TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (task_id, seq)
);

-- +goose Down
DROP TABLE transcript_entries;
DROP TABLE task_steps;
DROP TABLE tasks;
DROP TABLE messages;
DROP TABLE threads;
