-- name: CreateThread :exec
INSERT INTO threads (id, title, root_message_id, created_at) VALUES (?, ?, ?, ?);

-- name: Thread :one
SELECT id, title, root_message_id, created_at FROM threads WHERE id = ?;

-- name: AddMessage :exec
INSERT INTO messages (id, thread_id, author, text, created_at) VALUES (?, ?, ?, ?, ?);

-- Messages returns up to lim messages of one conversation, newest first:
-- with before set, only those added before that message. rowid gives
-- insertion order; IDs are random and times can tie.
-- name: Messages :many
SELECT id, thread_id, author, text, created_at FROM messages
WHERE messages.thread_id IS sqlc.narg(thread_id)
  AND (CAST(sqlc.arg(before) AS TEXT) = '' OR rowid < (SELECT m.rowid FROM messages m WHERE m.id = sqlc.arg(before)))
ORDER BY rowid DESC
LIMIT sqlc.arg(lim);
