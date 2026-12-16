package store

import "testing"

func TestMemory(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()

	if got, err := s.Memory(ctx); err != nil || got != "" {
		t.Fatalf("Memory before any write = %q, %v; want empty", got, err)
	}
	for _, text := range []string{"Prefers aisle seats.", "Prefers aisle seats.\nNo calls before 10."} {
		if err := s.SetMemory(ctx, text); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Memory(ctx); err != nil || got != text {
			t.Errorf("Memory after SetMemory(%q) = %q, %v", text, got, err)
		}
	}
}
