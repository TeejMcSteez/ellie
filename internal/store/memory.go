package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Memory returns the gateway's notes document, or "" if nothing has been
// written yet.
func (s *Store) Memory(ctx context.Context) (string, error) {
	var text string
	err := s.read.QueryRowContext(ctx, `SELECT text FROM memory WHERE id = 1`).Scan(&text)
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
	_, err := s.write.ExecContext(ctx, `
		INSERT INTO memory (id, text, updated_at) VALUES (1, ?, ?)
		ON CONFLICT (id) DO UPDATE SET text = excluded.text, updated_at = excluded.updated_at`,
		text, millis(s.stamp()))
	if err != nil {
		return fmt.Errorf("store: set memory: %w", err)
	}
	return nil
}
