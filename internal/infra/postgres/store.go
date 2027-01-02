// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/pressly/goose/v3"

	// PostgreSQL driver.
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

//go:embed migrations/*.sql
var embedMigrations embed.FS

// gooseLogger routes goose's migration messages through the structured
// logger instead of the standard library's plain-text stderr logger.
type gooseLogger struct{}

func (gooseLogger) Printf(format string, v ...any) {
	log.Info(strings.TrimSpace(fmt.Sprintf(format, v...)), "component", "migrations")
}

// Fatalf only logs: goose returns its errors, and a store must never end the
// process it runs in.
func (gooseLogger) Fatalf(format string, v ...any) {
	log.Error(strings.TrimSpace(fmt.Sprintf(format, v...)), "component", "migrations")
}

// Store implements domain.Store using PostgreSQL.
type Store struct {
	sqlquery.ProvisioningRuns
	db *sql.DB
	*sqlquery.Publications
	sqlquery.Ceremonies
	sqlquery.AttachmentUploads
}

// Open creates a new PostgreSQL store, running migrations.
func Open(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	if err := migrate(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}

	return &Store{db: db, ProvisioningRuns: sqlquery.ProvisioningRuns{DB: db, Postgres: true, IsUnique: isUniqueViolation}, Publications: sqlquery.NewPublications(db, true), Ceremonies: newCeremonies(db),
		AttachmentUploads: sqlquery.AttachmentUploads{DB: db, Postgres: true, IsUnique: isUniqueViolation}}, nil
}

// migrate brings db up to the latest migration and backfills keys. It uses a
// goose Provider rather than goose's global state, so that stores of several
// databases or schemas can open at once in one process.
func migrate(ctx context.Context, db *sql.DB) error {
	fsys, err := fs.Sub(embedMigrations, "migrations")
	if err != nil {
		return fmt.Errorf("migrations fs: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, fsys, goose.WithLogger(gooseLogger{}), goose.WithVerbose(true),
		goose.WithDisableGlobalRegistry(true)) // that has the migrations of other modules in the process
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return backfillKeys(ctx, db)
}

// Ping verifies that the PostgreSQL connection is alive.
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
