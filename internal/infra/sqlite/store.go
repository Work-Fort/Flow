// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sync"

	"github.com/pressly/goose/v3"
	sqlitedrv "modernc.org/sqlite"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

//go:embed migrations/*.sql
var embedMigrations embed.FS

// connParams are the driver parameters every Flow SQLite connection uses.
// SQLite lets one connection write at a time; busy_timeout is how long (ms) the
// others wait for their turn before they fail with "database is locked". Waiting
// writers don't queue, so an unlucky one can wait much longer than one write
// takes. Large deletes go through deleteInBatches to keep the lock short.
const connParams = "?_pragma=journal_mode(wal)&_pragma=foreign_keys(on)&_pragma=busy_timeout(15000)&_txlock=immediate"

// Store implements domain.Store using SQLite.
type Store struct {
	sqlquery.ProvisioningRuns
	db *sql.DB
	*sqlquery.Publications
	sqlquery.Ceremonies
	sqlquery.AttachmentUploads
}

// Open creates a new SQLite store, running migrations.
//
// An empty dsn or ":memory:" opens a private in-memory database. Those are
// not migrated one by one: the first in-memory open in the process builds a
// migrated template once, and every in-memory open copies it with SQLite's
// online backup, which keeps tests that open many stores fast.
func Open(dsn string) (*Store, error) {
	if dsn == "" || dsn == ":memory:" {
		return openMemory()
	}

	db, err := sql.Open("sqlite", dsn+connParams)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if err := migrate(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, ProvisioningRuns: sqlquery.ProvisioningRuns{DB: db, IsUnique: isUniqueViolation}, Publications: sqlquery.NewPublications(db, false), Ceremonies: newCeremonies(db),
		AttachmentUploads: sqlquery.AttachmentUploads{DB: db, IsUnique: isUniqueViolation}}, nil
}

// migrate brings db up to the latest migration and backfills keys. It uses
// a goose Provider rather than goose's global state, so concurrent opens do
// not race.
func migrate(ctx context.Context, db *sql.DB) error {
	fsys, err := fs.Sub(embedMigrations, "migrations")
	if err != nil {
		return fmt.Errorf("migrations fs: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, fsys,
		goose.WithDisableGlobalRegistry(true)) // that has the migrations of other modules in the process
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return backfillKeys(ctx, db)
}

// memTemplate is the process-wide migrated in-memory template. It lives in
// a named memdb database, which stays alive while conn is held open and can
// be read by other connections in the process.
var memTemplate struct {
	once sync.Once
	uri  string
	db   *sql.DB
	conn *sql.Conn // pinned so the memdb database is never dropped
	err  error
}

// templateURI returns the URI of the migrated in-memory template, building
// it on first use.
func templateURI() (string, error) {
	memTemplate.once.Do(func() {
		ctx := context.Background()
		const uri = "file:/flow-sqlite-template?vfs=memdb"
		db, err := sql.Open("sqlite", uri+"&_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)&_txlock=immediate")
		if err != nil {
			memTemplate.err = fmt.Errorf("open sqlite template: %w", err)
			return
		}
		db.SetMaxOpenConns(1)
		if err := migrate(ctx, db); err != nil {
			db.Close()
			memTemplate.err = fmt.Errorf("sqlite template: %w", err)
			return
		}
		conn, err := db.Conn(ctx)
		if err != nil {
			db.Close()
			memTemplate.err = fmt.Errorf("open sqlite template: %w", err)
			return
		}
		memTemplate.uri, memTemplate.db, memTemplate.conn = uri, db, conn
	})
	return memTemplate.uri, memTemplate.err
}

// restorer is the backup API of modernc.org/sqlite's driver connection.
type restorer interface {
	NewRestore(srcURI string) (*sqlitedrv.Backup, error)
}

// openMemory opens a private in-memory database and fills it from the
// migrated template.
func openMemory() (*Store, error) {
	uri, err := templateURI()
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", ":memory:"+connParams)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Each connection to ":memory:" is its own database; keep exactly one
	// and never let the pool drop it.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	err = conn.Raw(func(dc any) error {
		r, ok := dc.(restorer)
		if !ok {
			return fmt.Errorf("sqlite driver connection %T has no backup API", dc)
		}
		bk, err := r.NewRestore(uri)
		if err != nil {
			return err
		}
		if _, err := bk.Step(-1); err != nil {
			bk.Finish()
			return err
		}
		return bk.Finish()
	})
	conn.Close()
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("restore sqlite template: %w", err)
	}
	return &Store{db: db, ProvisioningRuns: sqlquery.ProvisioningRuns{DB: db, IsUnique: isUniqueViolation}, Publications: sqlquery.NewPublications(db, false), Ceremonies: newCeremonies(db),
		AttachmentUploads: sqlquery.AttachmentUploads{DB: db, IsUnique: isUniqueViolation}}, nil
}

// Ping verifies that the SQLite connection is alive.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Close closes the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// Compile-time check: *Store satisfies the full domain.Store
// aggregator. Updating the aggregator (Task 2) without implementing
// the new methods (Tasks 3-4) breaks the build here.
var _ domain.Store = (*Store)(nil)
