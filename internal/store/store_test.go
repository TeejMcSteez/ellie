package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// testTime is the clock of every store opened by openTest.
var testTime = time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)

// openTest opens a fresh database in a temporary directory, closed when the
// test ends.
func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "ellie.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return testTime }
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func schemaVersion(t *testing.T, s *Store) (version, rows int) {
	t.Helper()
	err := s.read.QueryRowContext(t.Context(),
		`SELECT coalesce(max(version), 0), count(*) FROM schema_migrations`).Scan(&version, &rows)
	if err != nil {
		t.Fatal(err)
	}
	return version, rows
}

func TestOpenMigratesAndReopens(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ellie.db")
	ms, err := loadMigrations(migrationFS)
	if err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if v, n := schemaVersion(t, s); v != len(ms) || n != len(ms) {
		t.Errorf("after first open: version %d with %d rows, want %d", v, n, len(ms))
	}
	if _, err := s.AddMessage(ctx, "", "user", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if v, n := schemaVersion(t, s); v != len(ms) || n != len(ms) {
		t.Errorf("after reopen: version %d with %d rows, want %d", v, n, len(ms))
	}
	got, err := s.Messages(ctx, "", Page{})
	if err != nil || len(got) != 1 {
		t.Errorf("after reopen: messages %v, %v; want the one message", got, err)
	}
}

func TestOpenRefusesNewerDatabase(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ellie.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (9999, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if s, err := Open(ctx, path); err == nil {
		t.Fatal("Open() of a newer database succeeded", s.Close())
	} else if !strings.Contains(err.Error(), "9999") {
		t.Errorf("Open() error = %v, want it to name the version", err)
	}
}

func TestOpenFailsOnBadPath(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{
		filepath.Join(dir, "missing", "ellie.db"),
		filepath.Join(dir, "what?.db"),
	} {
		if s, err := Open(context.Background(), path); err == nil {
			t.Errorf("Open(%q) succeeded; Close: %v", path, s.Close())
		}
	}
}

func TestLoadMigrations(t *testing.T) {
	file := func(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }
	tests := []struct {
		name     string
		fsys     fstest.MapFS
		versions []int
		wantErr  bool
	}{
		{
			name:     "in order",
			fsys:     fstest.MapFS{"migrations/0002_b.sql": file("B"), "migrations/0001_a.sql": file("A")},
			versions: []int{1, 2},
		},
		{name: "none", fsys: fstest.MapFS{}},
		{name: "no number", fsys: fstest.MapFS{"migrations/core.sql": file("A")}, wantErr: true},
		{name: "zero", fsys: fstest.MapFS{"migrations/0000_a.sql": file("A")}, wantErr: true},
		{name: "gap", fsys: fstest.MapFS{"migrations/0001_a.sql": file("A"), "migrations/0003_c.sql": file("C")}, wantErr: true},
		{name: "not starting at one", fsys: fstest.MapFS{"migrations/0002_b.sql": file("B")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms, err := loadMigrations(tt.fsys)
			if (err != nil) != tt.wantErr {
				t.Fatalf("loadMigrations() error = %v, want error: %v", err, tt.wantErr)
			}
			var versions []int
			for _, m := range ms {
				versions = append(versions, m.version)
			}
			if len(versions) != len(tt.versions) {
				t.Fatalf("versions = %v, want %v", versions, tt.versions)
			}
			for i := range versions {
				if versions[i] != tt.versions[i] {
					t.Errorf("versions = %v, want %v", versions, tt.versions)
				}
			}
		})
	}
}

func TestNewID(t *testing.T) {
	seen := make(map[string]bool)
	for range 1000 {
		id := newID("msg")
		if !strings.HasPrefix(id, "msg_") || len(id) != len("msg_")+16 {
			t.Fatalf("newID() = %q", id)
		}
		if seen[id] {
			t.Fatalf("newID() repeated %q", id)
		}
		seen[id] = true
	}
}
