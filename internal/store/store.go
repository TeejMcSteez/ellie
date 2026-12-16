// Package store keeps one gateway's state in its own SQLite database: the
// conversation, tasks, run transcripts and notes. It is the only package that
// writes SQL, and it knows nothing of the packages that use it, so its row
// types are plain data and its errors are ErrNotFound and ErrConflict.
//
// A Store has one connection for writes, so writes never contend with each
// other, and a small pool of read-only connections; with WAL, reads do not
// wait for writes.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

var (
	// ErrNotFound means the row asked for does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the row is not in the state the caller expected.
	ErrConflict = errors.New("conflict")
)

// readConns is the size of the read-only connection pool.
const readConns = 4

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is one gateway's database. It is safe for concurrent use.
type Store struct {
	write *sql.DB
	read  *sql.DB
	now   func() time.Time
}

// Open opens or creates the database file at path and applies any
// migrations it has not seen yet.
func Open(ctx context.Context, path string) (*Store, error) {
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("store: database path %q must not contain ? or #", path)
	}
	write, err := openDB(path, "_txlock=immediate", 1)
	if err != nil {
		return nil, err
	}
	s := &Store{write: write, now: time.Now}
	if err := s.migrate(ctx); err != nil {
		return nil, errors.Join(err, write.Close())
	}
	// The read pool is opened after migrating, so its first connection
	// cannot race the creation of the WAL file.
	if s.read, err = openDB(path, "_pragma=query_only(1)", readConns); err != nil {
		return nil, errors.Join(err, write.Close())
	}
	return s, nil
}

func openDB(file, extra string, conns int) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	dsn := "file:" + file + "?" + q.Encode() + "&" + extra
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", file, err)
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	db.SetConnMaxLifetime(0)
	return db, nil
}

// Close closes the database.
func (s *Store) Close() error {
	return errors.Join(s.read.Close(), s.write.Close())
}

// migration is one numbered SQL file.
type migration struct {
	version int
	name    string
	sql     string
}

// loadMigrations reads the embedded migrations in version order. File names
// start with a version number and an underscore, such as 0001_core.sql, and
// versions count up from 1 with no gaps, so version n is ms[n-1].
func loadMigrations(fsys fs.FS) ([]migration, error) {
	names, err := fs.Glob(fsys, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, name := range names { // Glob returns names in lexical order
		base := path.Base(name)
		num, _, ok := strings.Cut(base, "_")
		version, err := strconv.Atoi(num)
		if !ok || err != nil || version <= 0 {
			return nil, fmt.Errorf("store: migration %s: name must start with a version number and _", base)
		}
		if want := len(ms) + 1; version != want {
			return nil, fmt.Errorf("store: migration %s: want version %d, so that versions count up from 1", base, want)
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{version: version, name: base, sql: string(data)})
	}
	return ms, nil
}

// migrate applies, each in its own transaction, the migrations newer than
// the database's version. It refuses a database written by a newer binary.
func (s *Store) migrate(ctx context.Context) error {
	ms, err := loadMigrations(migrationFS)
	if err != nil {
		return err
	}
	if _, err := s.write.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	var current int
	if err := s.write.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if current > len(ms) {
		return fmt.Errorf("store: database is at version %d but this binary knows only %d", current, len(ms))
	}
	for _, m := range ms[current:] {
		err := s.inTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				m.version, s.now().UnixMilli())
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
	}
	return nil
}

// inTx runs fn in a write transaction, committing if it returns nil.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// idEncoding is lower-case base32 without padding, so IDs are safe in URLs
// and easy to read aloud.
var idEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// newID returns a random ID with the given prefix, such as "msg_k3v…".
func newID(prefix string) string {
	b := make([]byte, 10)
	rand.Read(b) // never returns an error
	return prefix + "_" + idEncoding.EncodeToString(b)
}

// stamp returns the current time as it will read back from the database.
func (s *Store) stamp() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

// millis and fromMillis convert between time.Time and the stored form.
func millis(t time.Time) int64 { return t.UnixMilli() }

func fromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// nullString stores "" as NULL.
func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
