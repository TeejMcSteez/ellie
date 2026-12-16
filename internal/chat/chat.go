// Package chat owns a gateway's conversation: the main conversation and the
// threads that hang off it. It stores a message before publishing it, so a
// client that misses an event can always reread the store.
//
// chat imports store, bus and protocol, and nothing that runs agents.
package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/store"
)

// Event topics published by this package. Each event's data is the Message
// or Thread it names.
const (
	TopicMessageCreated = "message.created"
	TopicThreadCreated  = "thread.created"
)

// Author says who wrote a message.
type Author string

// The authors of messages.
const (
	AuthorUser   Author = "user"   // the person using Ellie
	AuthorAgent  Author = "agent"  // an agent's reply or report
	AuthorSystem Author = "system" // Ellie itself, such as a note that a task finished
)

// Valid reports whether a is one of the defined authors.
func (a Author) Valid() bool {
	switch a {
	case AuthorUser, AuthorAgent, AuthorSystem:
		return true
	}
	return false
}

// Message is one message in the main conversation or a thread.
type Message struct {
	ID        string    `json:"id"`
	ThreadID  string    `json:"threadId,omitempty"` // "" for the main conversation
	Author    Author    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
}

// Thread is a side conversation, rooted on a message or opened for a task.
type Thread struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	RootMessageID string    `json:"rootMessageId,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Page selects a window of a conversation, oldest first: up to Limit
// messages added before the one with ID Before. Limit 0 means 50, and at
// most 500 are returned.
type Page struct {
	Before string `json:"before,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// SendInput is a message to add.
type SendInput struct {
	ThreadID string // "" for the main conversation
	Author   Author
	Text     string
}

// Service adds and lists messages and threads.
type Service struct {
	store *store.Store
	bus   *bus.Bus
}

// New returns a Service that keeps messages in st and publishes on b.
func New(st *store.Store, b *bus.Bus) *Service {
	return &Service{store: st, bus: b}
}

// Send stores a message and publishes message.created. The thread, if
// given, must exist, and the text must not be blank.
func (s *Service) Send(ctx context.Context, in SendInput) (Message, error) {
	if !in.Author.Valid() {
		return Message{}, protocol.Errorf(protocol.CodeBadRequest, "unknown author %q", in.Author)
	}
	if strings.TrimSpace(in.Text) == "" {
		return Message{}, protocol.Errorf(protocol.CodeBadRequest, "message text is empty")
	}
	if in.ThreadID != "" {
		if _, err := s.Thread(ctx, in.ThreadID); err != nil {
			return Message{}, err
		}
	}
	row, err := s.store.AddMessage(ctx, in.ThreadID, string(in.Author), in.Text)
	if err != nil {
		return Message{}, err
	}
	m := fromStoreMessage(row)
	if err := s.bus.Publish(TopicMessageCreated, m); err != nil {
		return Message{}, err
	}
	return m, nil
}

// List returns a page of a conversation's messages in the order they were
// added. threadID "" is the main conversation.
func (s *Service) List(ctx context.Context, threadID string, page Page) ([]Message, error) {
	rows, err := s.store.Messages(ctx, threadID, store.Page{Before: page.Before, Limit: page.Limit})
	if err != nil {
		return nil, err
	}
	ms := make([]Message, len(rows))
	for i, row := range rows {
		ms[i] = fromStoreMessage(row)
	}
	return ms, nil
}

// CreateThread stores a new thread and publishes thread.created.
// rootMessageID may be "".
func (s *Service) CreateThread(ctx context.Context, title, rootMessageID string) (Thread, error) {
	if strings.TrimSpace(title) == "" {
		return Thread{}, protocol.Errorf(protocol.CodeBadRequest, "thread title is empty")
	}
	row, err := s.store.CreateThread(ctx, title, rootMessageID)
	if err != nil {
		return Thread{}, err
	}
	t := fromStoreThread(row)
	if err := s.bus.Publish(TopicThreadCreated, t); err != nil {
		return Thread{}, err
	}
	return t, nil
}

// Thread returns the thread with the given ID, or a not_found error.
func (s *Service) Thread(ctx context.Context, id string) (Thread, error) {
	row, err := s.store.Thread(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return Thread{}, protocol.Errorf(protocol.CodeNotFound, "thread %s not found", id)
	}
	if err != nil {
		return Thread{}, fmt.Errorf("chat: %w", err)
	}
	return fromStoreThread(row), nil
}

func fromStoreMessage(m store.Message) Message {
	return Message{ID: m.ID, ThreadID: m.ThreadID, Author: Author(m.Author), Text: m.Text, CreatedAt: m.CreatedAt}
}

func fromStoreThread(t store.Thread) Thread {
	return Thread{ID: t.ID, Title: t.Title, RootMessageID: t.RootMessageID, CreatedAt: t.CreatedAt}
}
