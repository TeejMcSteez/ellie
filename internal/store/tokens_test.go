package store

import "testing"

func TestTokens(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()

	if n, err := s.TokenCount(ctx); err != nil || n != 0 {
		t.Fatalf("TokenCount on a new store = %d, %v; want 0", n, err)
	}
	if err := s.AddToken(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToken(ctx, "h1"); err == nil {
		t.Error("adding the same hash twice succeeded")
	}
	for hash, want := range map[string]bool{"h1": true, "h2": false} {
		if got, err := s.HasToken(ctx, hash); err != nil || got != want {
			t.Errorf("HasToken(%q) = %v, %v; want %v", hash, got, err, want)
		}
	}
	if n, err := s.TokenCount(ctx); err != nil || n != 1 {
		t.Errorf("TokenCount = %d, %v; want 1", n, err)
	}
}
