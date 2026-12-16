-- name: CreateDelegation :exec
INSERT INTO delegations (id, path, task_id, title, agent, state, seen_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: Delegation :one
SELECT * FROM delegations WHERE id = ?;

-- name: DelegationOf :one
SELECT * FROM delegations WHERE path = ? AND task_id = ?;

-- name: RecentDelegations :many
SELECT * FROM delegations ORDER BY updated_at DESC, rowid DESC LIMIT ?;

-- name: DelegationsNotIn :many
SELECT * FROM delegations WHERE state NOT IN (sqlc.slice(states)) ORDER BY created_at, rowid;

-- SetDelegationState changes nothing unless the delegation is in state from.
-- name: SetDelegationState :execrows
UPDATE delegations SET state = sqlc.arg(to), seen_at = sqlc.arg(seen_at), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from);
