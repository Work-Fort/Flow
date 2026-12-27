// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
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

func (gooseLogger) Fatalf(format string, v ...any) {
	log.Fatal(strings.TrimSpace(fmt.Sprintf(format, v...)), "component", "migrations")
}

// Store implements domain.Store using PostgreSQL.
type Store struct {
	sqlquery.ProvisioningRuns
	db *sql.DB
	*sqlquery.Publications
	sqlquery.Ceremonies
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

	goose.SetBaseFS(embedMigrations)
	goose.SetLogger(gooseLogger{})
	if err := goose.SetDialect(string(goose.DialectPostgres)); err != nil {
		db.Close()
		return nil, fmt.Errorf("set goose dialect: %w", err)
	}

	if err := goose.Up(db, "migrations"); err != nil {
		db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	if err := backfillKeys(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}

	return &Store{db: db, ProvisioningRuns: sqlquery.ProvisioningRuns{DB: db, Postgres: true, IsUnique: isUniqueViolation}, Publications: sqlquery.NewPublications(db, true), Ceremonies: newCeremonies(db)}, nil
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
