-- name: CreateRoutine :exec
INSERT INTO routines (id, name, schedule, prompt, agent, enabled, since, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateRoutine :execrows
UPDATE routines SET name = ?, schedule = ?, prompt = ?, agent = ?, enabled = ?, since = ?,
    last_task_id = ?, updated_at = ?
WHERE id = ?;

-- name: DeleteRoutine :execrows
DELETE FROM routines WHERE id = ?;

-- name: Routine :one
SELECT * FROM routines WHERE id = ?;

-- name: Routines :many
SELECT * FROM routines ORDER BY created_at, rowid;
