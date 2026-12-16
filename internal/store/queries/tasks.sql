-- name: CreateTask :exec
INSERT INTO tasks (id, title, brief, agent, thread_id, state, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: Task :one
SELECT * FROM tasks WHERE id = ?;

-- name: TaskExists :one
SELECT EXISTS (SELECT 1 FROM tasks WHERE id = ?);

-- name: TaskSteps :many
SELECT text, done FROM task_steps WHERE task_id = ? ORDER BY position;

-- name: TaskIDsInState :many
SELECT id FROM tasks WHERE state = ? ORDER BY created_at, rowid;

-- name: RecentTaskIDs :many
SELECT id FROM tasks ORDER BY updated_at DESC, rowid DESC LIMIT ?;

-- SetTaskState changes nothing unless the task is in state from.
-- name: SetTaskState :execrows
UPDATE tasks SET state = sqlc.arg(to), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from);

-- FinishTask changes nothing unless the task is in state from.
-- name: FinishTask :execrows
UPDATE tasks SET state = sqlc.arg(to), report = sqlc.arg(report), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from);

-- name: TouchTask :exec
UPDATE tasks SET updated_at = ? WHERE id = ?;

-- name: DeleteTaskSteps :exec
DELETE FROM task_steps WHERE task_id = ?;

-- name: AddTaskStep :exec
INSERT INTO task_steps (task_id, position, text, done) VALUES (?, ?, ?, ?);
