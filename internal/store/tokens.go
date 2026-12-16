package store

import (
	"context"
	"fmt"

	"ellie/internal/store/query"
)

// AddToken records the hash of a new sign-in token.
func (s *Store) AddToken(ctx context.Context, hash string) error {
	if err := s.w.AddToken(ctx, query.AddTokenParams{Hash: hash, CreatedAt: millis(s.stamp())}); err != nil {
		return fmt.Errorf("store: add token: %w", err)
	}
	return nil
}

// HasToken reports whether a token with this hash was added.
func (s *Store) HasToken(ctx context.Context, hash string) (bool, error) {
	ok, err := s.r.HasToken(ctx, hash)
	if err != nil {
		return false, fmt.Errorf("store: has token: %w", err)
	}
	return ok, nil
}

// TokenCount returns how many sign-in tokens exist.
func (s *Store) TokenCount(ctx context.Context) (int, error) {
	n, err := s.r.TokenCount(ctx)
	if err != nil {
		return 0, fmt.Errorf("store: count tokens: %w", err)
	}
	return int(n), nil
}
