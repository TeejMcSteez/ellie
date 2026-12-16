-- Sign-in tokens for people using this gateway. Only a hash of each token is
-- kept, so a copy of the database cannot be used to sign in.

-- +goose Up
CREATE TABLE tokens (
    hash       TEXT PRIMARY KEY,
    created_at INTEGER NOT NULL
);

-- +goose Down
DROP TABLE tokens;
