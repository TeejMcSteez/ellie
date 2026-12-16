-- name: LastTranscriptSeq :one
SELECT CAST(coalesce(max(seq), 0) AS INTEGER) FROM transcript_entries WHERE task_id = ?;

-- name: AddTranscriptEntry :exec
INSERT INTO transcript_entries (task_id, seq, data, created_at) VALUES (?, ?, ?, ?);

-- name: Transcript :many
SELECT seq, data, created_at FROM transcript_entries WHERE task_id = ? ORDER BY seq;
