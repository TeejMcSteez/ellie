package store

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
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

// schemaVersion returns the newest applied migration and how many are
// applied, as goose records them.
func schemaVersion(t *testing.T, s *Store) (version, applied int) {
	t.Helper()
	err := s.read.QueryRowContext(t.Context(),
		`SELECT coalesce(max(version_id), 0), count(*) FROM goose_db_version WHERE version_id > 0`).
		Scan(&version, &applied)
	if err != nil {
		t.Fatal(err)
	}
	return version, applied
}

// migrationCount is how many migrations the binary has.
func migrationCount(t *testing.T) int {
	t.Helper()
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

func TestOpenMigratesAndReopens(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ellie.db")
	want := migrationCount(t)

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if v, n := schemaVersion(t, s); v != want || n != want {
		t.Errorf("after first open: version %d with %d applied, want %d", v, n, want)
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
	if v, n := schemaVersion(t, s); v != want || n != want {
		t.Errorf("after reopen: version %d with %d applied, want %d", v, n, want)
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
	if _, err := s.write.ExecContext(ctx, `INSERT INTO goose_db_version (version_id, is_applied) VALUES (9999, 1)`); err != nil {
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

// TestOpenAdoptsLegacyVersions opens databases made before migrations ran
// on goose, which list their versions in schema_migrations.
func TestOpenAdoptsLegacyVersions(t *testing.T) {
	// The binaries that wrote schema_migrations knew migrations 1 to 5, so
	// a database can be left at any of those versions.
	const oldest, newest = 1, 5
	all := migrationCount(t)
	for applied := oldest; applied <= newest; applied++ {
		t.Run(fmt.Sprintf("at version %d", applied), func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "ellie.db")
			makeLegacy(t, path, applied)

			s, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			if v, n := schemaVersion(t, s); v != all || n != all {
				t.Errorf("version %d with %d applied, want %d", v, n, all)
			}
			var legacy bool
			if err := s.read.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE name = 'schema_migrations')`).Scan(&legacy); err != nil {
				t.Fatal(err)
			}
			if legacy {
				t.Error("schema_migrations is still there")
			}
			got, err := s.Messages(ctx, "", Page{})
			if err != nil || len(got) != 1 || got[0].Text != "from before" {
				t.Errorf("messages = %v, %v; want the old one", got, err)
			}
			if _, err := s.CreateRoutine(ctx, Routine{Name: "r", Schedule: "daily 09:00"}); err != nil {
				t.Errorf("CreateRoutine() after adopting: %v", err)
			}
		})
	}
}

// makeLegacy builds at path the database an old binary would have left
// after running the first n migrations: their tables, one message, and
// their versions in schema_migrations rather than goose's table.
func makeLegacy(t *testing.T, path string, n int) {
	t.Helper()
	ctx := t.Context()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	fsys, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, s.write, fsys, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, int64(n)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMessage(ctx, "", "user", "from before"); err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`DROP TABLE goose_db_version`,
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`,
	}
	for v := 1; v <= n; v++ {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO schema_migrations VALUES (%d, 0)`, v))
	}
	for _, q := range stmts {
		if _, err := s.write.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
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
