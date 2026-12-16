-- Delegations: tasks this gateway started on a gateway below it. state is
-- the task's state as last seen; the task itself lives in that gateway.

-- +goose Up
CREATE TABLE delegations (
    id         TEXT PRIMARY KEY,
    path       TEXT NOT NULL,   -- the gateway that runs the task, relative to this one
    task_id    TEXT NOT NULL,   -- the task's ID in that gateway
    title      TEXT NOT NULL,
    agent      TEXT NOT NULL,
    state      TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (path, task_id)
);

CREATE INDEX delegations_state ON delegations (state);
CREATE INDEX delegations_updated ON delegations (updated_at);

-- +goose Down
DROP TABLE delegations;
