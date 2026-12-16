-- name: Memory :one
SELECT text FROM memory WHERE id = 1;

-- name: SetMemory :exec
INSERT INTO memory (id, text, updated_at) VALUES (1, ?, ?)
ON CONFLICT (id) DO UPDATE SET text = excluded.text, updated_at = excluded.updated_at;
