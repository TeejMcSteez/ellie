// Package store keeps one gateway's state in its own SQLite database: the
// conversation, tasks, run transcripts and notes. It is the only package that
// writes SQL, and it knows nothing of the packages that use it, so its row
// types are plain data and its errors are ErrNotFound and ErrConflict.
//
// The schema is the goose migrations in migrations/, applied on Open. The
// SQL is in queries/, from which sqlc generates the query package; the
// store's methods turn its rows into the types here.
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
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"ellie/internal/store/query"
)

var (
	// ErrNotFound means the row asked for does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the row is not in the state the caller expected.
	ErrConflict = errors.New("conflict")
)

// readConns is the size of the read-only connection pool.
const readConns = 4

//go:generate go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is one gateway's database. It is safe for concurrent use.
type Store struct {
	write *sql.DB
	read  *sql.DB
	w     *query.Queries // on write
	r     *query.Queries // on read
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
	s.w, s.r = query.New(s.write), query.New(s.read)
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

// migrate brings the database up to the newest migration, each in its own
// transaction, and refuses a database written by a newer binary.
func (s *Store) migrate(ctx context.Context) error {
	versions, err := database.NewStore(database.DialectSQLite3, goose.DefaultTablename)
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	if err := s.adoptLegacyVersions(ctx, versions); err != nil {
		return fmt.Errorf("store: adopt old schema versions: %w", err)
	}
	fsys, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectCustom, s.write, fsys,
		goose.WithStore(versions), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	current, newest, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if current > newest {
		return fmt.Errorf("store: database is at version %d but this binary knows only %d", current, newest)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

// adoptLegacyVersions moves a database made before migrations ran on goose
// onto goose's version table. Such a database lists its versions in a
// schema_migrations table, and they are the same files, so each one is
// marked as applied in goose's table and the old table is dropped.
func (s *Store) adoptLegacyVersions(ctx context.Context, versions database.Store) error {
	var legacy bool
	if err := s.write.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations')`).
		Scan(&legacy); err != nil {
		return err
	}
	if !legacy {
		return nil
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	err = func() error {
		rows, err := tx.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
		if err != nil {
			return err
		}
		var applied []int64
		for rows.Next() {
			var v int64
			if err := rows.Scan(&v); err != nil {
				return errors.Join(err, rows.Close())
			}
			applied = append(applied, v)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if err := versions.CreateVersionTable(ctx, tx); err != nil {
			return err
		}
		// goose starts every table with version 0, meaning an empty schema.
		for _, v := range append([]int64{0}, applied...) {
			if err := versions.Insert(ctx, tx, database.InsertRequest{Version: v}); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DROP TABLE schema_migrations`)
		return err
	}()
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// inTx runs fn in a write transaction, committing if it returns nil.
func (s *Store) inTx(ctx context.Context, fn func(*query.Queries) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(s.w.WithTx(tx)); err != nil {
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

// millisOrZero and fromMillisOrZero store the zero time as 0, for columns
// where 0 means not known.
func millisOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return millis(t)
}

func fromMillisOrZero(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return fromMillis(ms)
}

// storedTime returns t as it will read back from the database.
func storedTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC().Truncate(time.Millisecond)
}

// boolInt stores a bool as SQLite does, as 0 or 1.
func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// nullString stores "" as NULL.
func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
