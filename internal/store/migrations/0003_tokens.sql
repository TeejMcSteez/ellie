-- Sign-in tokens for people using this gateway. Only a hash of each token is
-- kept, so a copy of the database cannot be used to sign in.

CREATE TABLE tokens (
    hash       TEXT PRIMARY KEY,
    created_at INTEGER NOT NULL
);
