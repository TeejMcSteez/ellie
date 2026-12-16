package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ellie/internal/store/query"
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
	err := s.w.CreateThread(ctx, query.CreateThreadParams{
		ID:            t.ID,
		Title:         t.Title,
		RootMessageID: nullString(t.RootMessageID),
		CreatedAt:     millis(t.CreatedAt),
	})
	if err != nil {
		return Thread{}, fmt.Errorf("store: create thread: %w", err)
	}
	return t, nil
}

// Thread returns the thread with the given ID.
func (s *Store) Thread(ctx context.Context, id string) (Thread, error) {
	row, err := s.r.Thread(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, fmt.Errorf("store: thread %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Thread{}, fmt.Errorf("store: thread %s: %w", id, err)
	}
	return Thread{
		ID:            row.ID,
		Title:         row.Title,
		RootMessageID: row.RootMessageID.String,
		CreatedAt:     fromMillis(row.CreatedAt),
	}, nil
}

// AddMessage stores a new message and returns it with its ID and time set.
// The thread, if any, must exist.
func (s *Store) AddMessage(ctx context.Context, threadID, author, text string) (Message, error) {
	m := Message{ID: newID("msg"), ThreadID: threadID, Author: author, Text: text, CreatedAt: s.stamp()}
	err := s.w.AddMessage(ctx, query.AddMessageParams{
		ID:        m.ID,
		ThreadID:  nullString(m.ThreadID),
		Author:    m.Author,
		Text:      m.Text,
		CreatedAt: millis(m.CreatedAt),
	})
	if err != nil {
		return Message{}, fmt.Errorf("store: add message: %w", err)
	}
	return m, nil
}

// Messages returns a page of a conversation's messages in the order they
// were added. threadID "" is the main conversation.
func (s *Store) Messages(ctx context.Context, threadID string, page Page) ([]Message, error) {
	rows, err := s.r.Messages(ctx, query.MessagesParams{
		ThreadID: nullString(threadID),
		Before:   page.Before,
		Lim:      int64(page.limit()),
	})
	if err != nil {
		return nil, fmt.Errorf("store: list messages: %w", err)
	}
	// The query returns the newest first, so that LIMIT keeps the newest.
	var ms []Message
	for i := len(rows) - 1; i >= 0; i-- {
		ms = append(ms, Message{
			ID:        rows[i].ID,
			ThreadID:  rows[i].ThreadID.String,
			Author:    rows[i].Author,
			Text:      rows[i].Text,
			CreatedAt: fromMillis(rows[i].CreatedAt),
		})
	}
	return ms, nil
}
