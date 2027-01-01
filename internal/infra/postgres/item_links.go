// SPDX-License-Identifier: Apache-2.0
package postgres

// This file is identical in the sqlite and postgres packages except for the
// package clause: queries go through q().

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

// itemLinkTx runs fn in a transaction that is serialised with every other
// change of links between items, so concurrent links can't close a cycle
// that neither sees alone.
func (s *Store) itemLinkTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := lockMilestoneScope(ctx, tx, "work_item_links", "graph"); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// LinkWorkItems saves a link between two items in both directions.
func (s *Store) LinkWorkItems(ctx context.Context, link *domain.ExternalLink) error {
	if link.Adapter != domain.RuleLinkAdapter {
		return fmt.Errorf("%w: links between items have the adapter %s", domain.ErrValidation, domain.RuleLinkAdapter)
	}
	if link.WorkItemID == link.ExternalID {
		return fmt.Errorf("%w: an item can't be linked to itself", domain.ErrValidation)
	}
	link.Normalize()
	return s.itemLinkTx(ctx, func(tx *sql.Tx) error { return linkWorkItems(ctx, tx, link) })
}

// linkWorkItems is LinkWorkItems within a transaction that holds the lock of
// itemLinkTx.
func linkWorkItems(ctx context.Context, tx *sql.Tx, link *domain.ExternalLink) error {
	for _, id := range []string{link.WorkItemID, link.ExternalID} {
		var one int
		err := tx.QueryRowContext(ctx, q(`SELECT 1 FROM work_items WHERE id = ?`), id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: work_item %s", domain.ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("check linked work_item: %w", err)
		}
	}
	if blocker, blocked, ok := link.BlockedPair(); ok {
		g, err := blockGraph(ctx, tx)
		if err != nil {
			return err
		}
		// The link closes a cycle if the blocked item already blocks
		// the blocker.
		if path := g.Path(blocked, blocker); path != nil {
			return fmt.Errorf("%w: %s can't block %s, the links would form a cycle: %s", domain.ErrValidation,
				blocker, blocked, strings.Join(append(path, blocked), " blocks "))
		}
		gates, pinned, err := itemGates(ctx, tx, blocker)
		if err != nil {
			return err
		}
		if link.RequiredApproval && gates == 0 {
			return fmt.Errorf("%w: %s can't be a required approval: its workflow has no gate that approves it", domain.ErrValidation, blocker)
		}
		// Kept with the link, so that the requirement outlives the gate's
		// settings and the blocking item itself.
		link.RequiredApproval = link.RequiredApproval || pinned > 0
	}
	if err := upsertExternalLink(ctx, tx, link); err != nil {
		return err
	}
	inverse := link.Inverse()
	return upsertExternalLink(ctx, tx, &inverse)
}

// itemGates counts the gates of an item's template, and those that say who has to
// approve (domain.ApprovalConfig.Pinned).
func itemGates(ctx context.Context, tx *sql.Tx, itemID string) (gates, pinned int, err error) {
	err = tx.QueryRowContext(ctx, q(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN s.approval_human_only OR s.approval_allowed_approvers_json <> ''
		OR COALESCE(s.approval_approver_role_id, '') <> '' OR COALESCE(s.approval_required, 0) > 1 THEN 1 ELSE 0 END), 0)
		FROM work_items w JOIN workflow_instances i ON i.id = w.instance_id JOIN steps s ON s.template_id = i.template_id
		WHERE w.id = ? AND s.type = ? AND s.approval_mode IS NOT NULL`), itemID, string(domain.StepTypeGate)).Scan(&gates, &pinned)
	if err != nil {
		return 0, 0, fmt.Errorf("read the gates of the blocking item: %w", err)
	}
	return gates, pinned, nil
}

// DeleteExternalLink removes a link; one between items in both directions.
func (s *Store) DeleteExternalLink(ctx context.Context, link *domain.ExternalLink) error {
	return s.itemLinkTx(ctx, func(tx *sql.Tx) error { return deleteExternalLink(ctx, tx, link) })
}

func deleteExternalLink(ctx context.Context, tx *sql.Tx, link *domain.ExternalLink) error {
	l := *link
	l.Normalize()
	link = &l
	links := []domain.ExternalLink{*link}
	if link.Adapter == domain.RuleLinkAdapter {
		links = append(links, link.Inverse())
	}
	var deleted int64
	for _, l := range links {
		res, err := tx.ExecContext(ctx, q(`DELETE FROM external_links
			WHERE work_item_id = ? AND adapter = ? AND service_type = ? AND external_id = ?`),
			l.WorkItemID, l.Adapter, l.ServiceType, l.ExternalID)
		if err != nil {
			return fmt.Errorf("delete external_link: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete external_link: %w", err)
		}
		deleted += n
	}
	if deleted == 0 {
		return fmt.Errorf("%w: %s link %s of work_item %s to %s", domain.ErrNotFound, link.Adapter, link.ServiceType, link.WorkItemID, link.ExternalID)
	}
	return nil
}

// lockDependencies takes the lock of itemLinkTx if a transaction will change
// dependencies. Take it before any row lock.
func lockDependencies(ctx context.Context, tx *sql.Tx, ids ...[]string) error {
	if len(slices.Concat(ids...)) == 0 {
		return nil
	}
	return lockMilestoneScope(ctx, tx, "work_item_links", "graph")
}

// changeDependencies adds and removes blocked_by links of an item, in a
// transaction that called lockDependencies.
func changeDependencies(ctx context.Context, tx *sql.Tx, itemID string, add, remove []string) error {
	refused := func(id string, err error) error {
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: dependency %s: %s", domain.ErrValidation, id, err)
		}
		return err
	}
	for _, id := range remove {
		link := domain.DependencyLink(itemID, id)
		if err := deleteExternalLink(ctx, tx, &link); err != nil {
			return refused(id, err)
		}
	}
	for _, id := range add {
		if id == itemID {
			return fmt.Errorf("%w: an item can't depend on itself", domain.ErrValidation)
		}
		link := domain.DependencyLink(itemID, id)
		if err := linkWorkItems(ctx, tx, &link); err != nil {
			return refused(id, err)
		}
	}
	return nil
}

// GetBlockGraph reads the blocking links between existing items, and those of
// required approvals also when the other item is gone.
func (s *Store) GetBlockGraph(ctx context.Context) (*domain.BlockGraph, error) {
	return blockGraph(ctx, s.db)
}

func blockGraph(ctx context.Context, db queryer) (*domain.BlockGraph, error) {
	rows, err := db.QueryContext(ctx, q(`SELECT id, work_item_id, service_type, adapter, external_id, url, required_approval
		FROM external_links l WHERE adapter = ? AND service_type IN (?, ?)
		AND (l.required_approval OR EXISTS (SELECT 1 FROM work_items w WHERE w.id = l.external_id)) ORDER BY id`),
		domain.RuleLinkAdapter, domain.LinkTypeBlocks, domain.LinkTypeBlockedBy)
	if err != nil {
		return nil, fmt.Errorf("list blocking links: %w", err)
	}
	defer rows.Close()
	links, err := scanExternalLinks(rows)
	if err != nil {
		return nil, err
	}
	return domain.NewBlockGraph(links), nil
}

// ListBlockingPairs reads the blocking links of an instance's items.
func (s *Store) ListBlockingPairs(ctx context.Context, instanceID string) ([]domain.BlockingPair, error) {
	rows, err := s.db.QueryContext(ctx, q(sqlquery.BlockingPairsSQL), domain.RuleLinkAdapter, domain.LinkTypeBlockedBy,
		domain.RuleLinkAdapter, domain.LinkTypeBlocks, instanceID)
	if err != nil {
		return nil, fmt.Errorf("list blocking pairs: %w", err)
	}
	defer rows.Close()
	var out []domain.BlockingPair
	for rows.Next() {
		var p domain.BlockingPair
		if err := rows.Scan(&p.BlockedID, &p.BlockedTitle, &p.BlockedStepID,
			&p.BlockerID, &p.BlockerTitle, &p.BlockerStepID, &p.BlockerInstanceID); err != nil {
			return nil, fmt.Errorf("scan blocking pair: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
