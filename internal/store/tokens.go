package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// AddToken records the hash of a new sign-in token.
func (s *Store) AddToken(ctx context.Context, hash string) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO tokens (hash, created_at) VALUES (?, ?)`, hash, millis(s.stamp()))
	if err != nil {
		return fmt.Errorf("store: add token: %w", err)
	}
	return nil
}

// HasToken reports whether a token with this hash was added.
func (s *Store) HasToken(ctx context.Context, hash string) (bool, error) {
	var one int
	err := s.read.QueryRowContext(ctx, `SELECT 1 FROM tokens WHERE hash = ?`, hash).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: has token: %w", err)
	}
	return true, nil
}

// TokenCount returns how many sign-in tokens exist.
func (s *Store) TokenCount(ctx context.Context) (int, error) {
	var n int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM tokens`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count tokens: %w", err)
	}
	return n, nil
}
