// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// peerRow is the stored form of a domain.LocalPeer, whose key refuses to
// marshal itself.
type peerRow struct {
	BaseURL      string   `json:"base_url"`
	AdminKey     string   `json:"admin_key"`
	WorkerScopes []string `json:"worker_scopes"`
}

// ImportLocalSeed implements domain.LocalSeedStore.
func (s *Store) ImportLocalSeed(ctx context.Context, seed *domain.LocalSeed) error {
	// Before any key is written. SQLite gives new -wal and -shm files the
	// database file's mode.
	if err := s.restrictFiles(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin seed import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// First, so that the loser of a concurrent import stops here.
	if _, err := insertPolicyRevision(ctx, tx, 0, seed.Policy); err != nil {
		return err
	}
	if err := insertAuditEvent(ctx, tx, seed.Audit); err != nil {
		return err
	}
	for _, k := range seed.Keys {
		if err := insertAPIKey(ctx, tx, k); err != nil {
			return err
		}
	}
	if err := insertLocalSettings(ctx, tx, &seed.Settings); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit seed import: %w", err)
	}
	return nil
}

// restrictFiles makes the database file and its side files private to Flow.
func (s *Store) restrictFiles(ctx context.Context) error {
	var path string
	if err := s.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		return fmt.Errorf("locate database file: %w", err)
	}
	if path == "" { // in memory
		return nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("restrict database file: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("restrict database file: %w", err)
		}
	}
	return nil
}

func insertLocalSettings(ctx context.Context, q execer, ls *domain.LocalSettings) error {
	peers := make(map[string]peerRow, len(ls.Peers))
	for name, p := range ls.Peers {
		peers[name] = peerRow{BaseURL: p.BaseURL, AdminKey: p.AdminKey.Reveal(), WorkerScopes: p.WorkerScopes}
	}
	peersJSON, err := json.Marshal(peers)
	if err != nil {
		return errors.New("encode local peers")
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO local_settings (id, oidc_issuer, oidc_jwks_url, oidc_audience, oidc_client_id, peers_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		1, ls.OIDCIssuer, ls.OIDCJWKSURL, ls.OIDCAudience, ls.OIDCClientID, string(peersJSON), time.Now().UTC()); err != nil {
		return fmt.Errorf("insert local settings: %w", err)
	}
	return nil
}

// GetLocalSettings implements domain.LocalSeedStore.
func (s *Store) GetLocalSettings(ctx context.Context) (*domain.LocalSettings, error) {
	var ls domain.LocalSettings
	var peersJSON string
	err := s.db.QueryRowContext(ctx,
		`SELECT oidc_issuer, oidc_jwks_url, oidc_audience, oidc_client_id, peers_json FROM local_settings WHERE id = 1`).
		Scan(&ls.OIDCIssuer, &ls.OIDCJWKSURL, &ls.OIDCAudience, &ls.OIDCClientID, &peersJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: no local settings", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get local settings: %w", err)
	}
	var peers map[string]peerRow
	if err := json.Unmarshal([]byte(peersJSON), &peers); err != nil {
		return nil, errors.New("decode local peers: invalid stored value")
	}
	ls.Peers = make(map[string]domain.LocalPeer, len(peers))
	for name, p := range peers {
		ls.Peers[name] = domain.LocalPeer{BaseURL: p.BaseURL, AdminKey: domain.Secret(p.AdminKey), WorkerScopes: p.WorkerScopes}
	}
	return &ls, nil
}
