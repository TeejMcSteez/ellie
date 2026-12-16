package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Thread is a side conversation, rooted on a message or opened for a task.
type Thread struct {
	ID            string
	Title         string
	RootMessageID string // "" if the thread hangs off no message
	CreatedAt     time.Time
}

// Message is one message in the main conversation or in a thread.
type Message struct {
	ID        string
	ThreadID  string // "" for the main conversation
	Author    string
	Text      string
	CreatedAt time.Time
}

// Page selects a window of a list, oldest first. With Before set, only items
// added before the one with that ID are included; an unknown ID matches
// nothing. Limit 0 means DefaultLimit.
type Page struct {
	Before string
	Limit  int
}

// DefaultLimit and MaxLimit bound how many items one Page returns.
const (
	DefaultLimit = 50
	MaxLimit     = 500
)

func (p Page) limit() int {
	switch {
	case p.Limit <= 0:
		return DefaultLimit
	case p.Limit > MaxLimit:
		return MaxLimit
	default:
		return p.Limit
	}
}

// CreateThread stores a new thread and returns it with its ID and time set.
func (s *Store) CreateThread(ctx context.Context, title, rootMessageID string) (Thread, error) {
	t := Thread{ID: newID("thr"), Title: title, RootMessageID: rootMessageID, CreatedAt: s.stamp()}
	_, err := s.write.ExecContext(ctx,
		`INSERT INTO threads (id, title, root_message_id, created_at) VALUES (?, ?, ?, ?)`,
		t.ID, t.Title, nullString(t.RootMessageID), millis(t.CreatedAt))
	if err != nil {
		return Thread{}, fmt.Errorf("store: create thread: %w", err)
	}
	return t, nil
}

// Thread returns the thread with the given ID.
func (s *Store) Thread(ctx context.Context, id string) (Thread, error) {
	var (
		t       Thread
		root    sql.NullString
		created int64
	)
	err := s.read.QueryRowContext(ctx,
		`SELECT id, title, root_message_id, created_at FROM threads WHERE id = ?`, id).
		Scan(&t.ID, &t.Title, &root, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, fmt.Errorf("store: thread %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Thread{}, fmt.Errorf("store: thread %s: %w", id, err)
	}
	t.RootMessageID = root.String
	t.CreatedAt = fromMillis(created)
	return t, nil
}

// AddMessage stores a new message and returns it with its ID and time set.
// The thread, if any, must exist.
func (s *Store) AddMessage(ctx context.Context, threadID, author, text string) (Message, error) {
	m := Message{ID: newID("msg"), ThreadID: threadID, Author: author, Text: text, CreatedAt: s.stamp()}
	_, err := s.write.ExecContext(ctx,
		`INSERT INTO messages (id, thread_id, author, text, created_at) VALUES (?, ?, ?, ?, ?)`,
		m.ID, nullString(m.ThreadID), m.Author, m.Text, millis(m.CreatedAt))
	if err != nil {
		return Message{}, fmt.Errorf("store: add message: %w", err)
	}
	return m, nil
}

// Messages returns a page of a conversation's messages in the order they
// were added. threadID "" is the main conversation.
func (s *Store) Messages(ctx context.Context, threadID string, page Page) ([]Message, error) {
	// rowid gives insertion order; IDs are random and times can tie.
	const query = `
		SELECT id, thread_id, author, text, created_at FROM messages
		WHERE thread_id IS ?
		  AND (? = '' OR rowid < (SELECT rowid FROM messages WHERE id = ?))
		ORDER BY rowid DESC
		LIMIT ?`
	rows, err := s.read.QueryContext(ctx, query, nullString(threadID), page.Before, page.Before, page.limit())
	if err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	defer rows.Close()

	var ms []Message
	for rows.Next() {
		var (
			m       Message
			thread  sql.NullString
			created int64
		)
		if err := rows.Scan(&m.ID, &thread, &m.Author, &m.Text, &created); err != nil {
			return nil, fmt.Errorf("store: list messages: %w", err)
		}
		m.ThreadID = thread.String
		m.CreatedAt = fromMillis(created)
		ms = append(ms, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	slices.Reverse(ms)
	return ms, nil
}
