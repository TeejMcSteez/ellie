package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"ellie/internal/store/query"
)

// Memory returns the gateway's notes document, or "" if nothing has been
// written yet.
func (s *Store) Memory(ctx context.Context) (string, error) {
	text, err := s.r.Memory(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("store: memory: %w", err)
	}
	return text, nil
}

// SetMemory replaces the gateway's notes document.
func (s *Store) SetMemory(ctx context.Context, text string) error {
	if err := s.w.SetMemory(ctx, query.SetMemoryParams{Text: text, UpdatedAt: millis(s.stamp())}); err != nil {
		return fmt.Errorf("store: set memory: %w", err)
	}
	return nil
}
