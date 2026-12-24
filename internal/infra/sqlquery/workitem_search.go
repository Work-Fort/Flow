// SPDX-License-Identifier: Apache-2.0

// Package sqlquery holds SQL shared by the SQLite and Postgres stores.
package sqlquery

import (
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WorkItemSearchPatterns holds the arguments of a work item search query:
// Exact holds the lowercase IDs to compare with =, Prefix the LIKE patterns
// for an ID prefix match and Title the LIKE pattern for a title match. LIKE
// patterns escape %, _ and \ with \ (use ESCAPE '\').
type WorkItemSearchPatterns struct {
	Exact  [2]string
	Prefix [2]string
	Title  string
}

// SearchPatterns returns the search arguments for a non-empty query q.
func SearchPatterns(q string) WorkItemSearchPatterns {
	lower := strings.ToLower(q)
	withPrefix := lower
	if !strings.HasPrefix(lower, "wi_") {
		withPrefix = "wi_" + lower
	}
	return WorkItemSearchPatterns{
		Exact:  [2]string{lower, withPrefix},
		Prefix: [2]string{EscapeLike(lower) + "%", EscapeLike(withPrefix) + "%"},
		Title:  "%" + EscapeLike(lower) + "%",
	}
}

// EscapeLike escapes the LIKE wildcards %, _ and the escape character \ in s.
func EscapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Dialect holds the SQL that differs between the SQLite and Postgres stores.
type Dialect struct {
	// DueAt extracts fields.due_at as text (NULL when absent).
	DueAt string
}

// SQLiteDialect is the Dialect of the SQLite store.
var SQLiteDialect = Dialect{DueAt: `json_extract(fields, '$.due_at')`}

// PostgresDialect is the Dialect of the Postgres store.
var PostgresDialect = Dialect{DueAt: `(NULLIF(fields, '')::json ->> 'due_at')`}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func appendStrings(args []any, ss []string) []any {
	for _, s := range ss {
		args = append(args, s)
	}
	return args
}

// whereClause returns the WHERE conditions of f (without the query match) and
// their arguments. ok is false when f matches nothing.
func whereClause(f domain.WorkItemSearchFilter) (string, []any, bool) {
	if len(f.InstanceIDs) == 0 {
		return "", nil, false
	}
	conds := []string{`instance_id IN (` + placeholders(len(f.InstanceIDs)) + `)`}
	args := appendStrings(nil, f.InstanceIDs)
	if len(f.AssigneeIDs) > 0 || f.Unassigned {
		var or []string
		if len(f.AssigneeIDs) > 0 {
			or = append(or, `assigned_agent_id IN (`+placeholders(len(f.AssigneeIDs))+`)`)
			args = appendStrings(args, f.AssigneeIDs)
		}
		if f.Unassigned {
			or = append(or, `COALESCE(assigned_agent_id, '') = ''`)
		}
		conds = append(conds, `(`+strings.Join(or, ` OR `)+`)`)
	}
	if len(f.Priorities) > 0 {
		conds = append(conds, `priority IN (`+placeholders(len(f.Priorities))+`)`)
		args = appendStrings(args, f.Priorities)
	}
	for _, tag := range f.Tags {
		conds = append(conds, HasTag)
		args = append(args, TagPattern(tag))
	}
	if f.FilterSteps {
		if len(f.StepIDs) == 0 {
			return "", nil, false
		}
		conds = append(conds, `current_step_id IN (`+placeholders(len(f.StepIDs))+`)`)
		args = appendStrings(args, f.StepIDs)
	}
	if f.FilterAction {
		var or []string
		if len(f.ActionAssigneeIDs) > 0 {
			or = append(or, `assigned_agent_id IN (`+placeholders(len(f.ActionAssigneeIDs))+`)`)
			args = appendStrings(args, f.ActionAssigneeIDs)
		}
		if len(f.ActionStepIDs) > 0 {
			or = append(or, `current_step_id IN (`+placeholders(len(f.ActionStepIDs))+`)`)
			args = appendStrings(args, f.ActionStepIDs)
		}
		if len(or) == 0 {
			return "", nil, false
		}
		conds = append(conds, `(`+strings.Join(or, ` OR `)+`)`)
	}
	if f.SubjectKind != "" || len(f.SubjectAction) > 0 {
		cond, condArgs := subjectCondition(f)
		conds = append(conds, cond)
		args = append(args, condArgs...)
	}
	return strings.Join(conds, ` AND `), args, true
}

// subjectCondition keeps items whose newest gate subject at their current step
// has f's kind and action inputs. The subquery does not depend on the item, so
// that it can start from the indexes on kind and on (key, value).
func subjectCondition(f domain.WorkItemSearchFilter) (string, []any) {
	var args []any
	cond := `(id, current_step_id) IN (SELECT g.work_item_id, g.step_id FROM gate_subjects g
		WHERE NOT EXISTS (SELECT 1 FROM gate_subjects n WHERE n.work_item_id = g.work_item_id AND n.step_id = g.step_id AND n.seq > g.seq)`
	if f.SubjectKind != "" {
		cond += ` AND g.kind = ?`
		args = append(args, f.SubjectKind)
	}
	for _, in := range f.SubjectAction {
		cond += ` AND g.id IN (SELECT subject_id FROM gate_subject_actions WHERE key = ? AND value = ?)`
		args = append(args, in.Key, in.Value)
	}
	return cond + `)`, args
}

// orderBy returns the ORDER BY terms of sort (without the query rank).
func orderBy(d Dialect, sort string) string {
	switch sort {
	case domain.SortPriorityDesc:
		return `CASE priority WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 WHEN 'low' THEN 3 ELSE 4 END ASC, updated_at DESC, id ASC`
	case domain.SortCreatedDesc:
		return `created_at DESC, id ASC`
	case domain.SortDueAsc:
		return `CASE WHEN COALESCE(` + d.DueAt + `, '') = '' THEN 1 ELSE 0 END ASC, COALESCE(` + d.DueAt + `, '') ASC, updated_at DESC, id ASC`
	default:
		return `updated_at DESC, id ASC`
	}
}

const (
	matchExact  = `LOWER(id) = ? OR LOWER(id) = ?`
	matchPrefix = `LOWER(id) LIKE ? ESCAPE '\' OR LOWER(id) LIKE ? ESCAPE '\'`
	matchTitle  = `LOWER(title) LIKE ? ESCAPE '\'`
	matchDesc   = `LOWER(description) LIKE ? ESCAPE '\'`
)

// WorkItemSearchSQL builds the query and arguments of SearchWorkItems with ?
// placeholders, selecting columns. The SQLite and Postgres stores share it;
// Postgres numbers the placeholders. ok is false when f matches nothing.
func WorkItemSearchSQL(d Dialect, columns string, f domain.WorkItemSearchFilter) (sql string, args []any, ok bool) {
	if !f.Unlimited && f.Limit <= 0 {
		return "", nil, false
	}
	where, whereArgs, ok := whereClause(f)
	if !ok {
		return "", nil, false
	}
	page := ""
	var pageArgs []any
	if !f.Unlimited {
		page = ` LIMIT ? OFFSET ?`
		pageArgs = []any{f.Limit, max(f.Offset, 0)}
	}
	order := orderBy(d, f.Sort)
	query := strings.TrimSpace(f.Query)
	if query == "" {
		args = append(whereArgs, pageArgs...)
		return `SELECT ` + columns + ` FROM work_items WHERE ` + where + ` ORDER BY ` + order + page, args, true
	}
	p := SearchPatterns(query)
	sql = `SELECT ` + columns + ` FROM (
			SELECT ` + columns + `, CASE WHEN ` + matchExact + ` THEN 0 WHEN ` + matchPrefix + ` THEN 1 WHEN ` + matchTitle + ` THEN 2 ELSE 3 END AS search_rank
			FROM work_items
			WHERE ` + where + ` AND (` + matchExact + ` OR ` + matchPrefix + ` OR ` + matchTitle + ` OR ` + matchDesc + `)
		) ranked ORDER BY search_rank ASC, ` + order + page
	// The CASE comes before the WHERE in the inner SELECT, so its
	// placeholders come first.
	matchArgs := []any{p.Exact[0], p.Exact[1], p.Prefix[0], p.Prefix[1]}
	args = append(args, matchArgs...)
	args = append(args, p.Title)
	args = append(args, whereArgs...)
	args = append(args, matchArgs...)
	args = append(args, p.Title, p.Title)
	args = append(args, pageArgs...)
	return sql, args, true
}

// WorkItemCountSQL builds the query and arguments of CountWorkItems. ok is
// false when f matches nothing.
func WorkItemCountSQL(f domain.WorkItemSearchFilter) (sql string, args []any, ok bool) {
	where, args, ok := whereClause(f)
	if !ok {
		return "", nil, false
	}
	if query := strings.TrimSpace(f.Query); query != "" {
		p := SearchPatterns(query)
		where += ` AND (` + matchExact + ` OR ` + matchPrefix + ` OR ` + matchTitle + ` OR ` + matchDesc + `)`
		args = append(args, p.Exact[0], p.Exact[1], p.Prefix[0], p.Prefix[1], p.Title, p.Title)
	}
	return `SELECT COUNT(*) FROM work_items WHERE ` + where, args, true
}

// WorkItemStepCountSQL builds the query and arguments of CountWorkItemsByStep.
// It picks the newest row of each step instead of using MAX(updated_at),
// because SQLite returns an aggregated timestamp as text. ok is false without
// instances.
func WorkItemStepCountSQL(instanceIDs []string) (sql string, args []any, ok bool) {
	if len(instanceIDs) == 0 {
		return "", nil, false
	}
	return `SELECT instance_id, current_step_id, step_count, updated_at FROM (
			SELECT instance_id, current_step_id, updated_at,
				COUNT(*) OVER (PARTITION BY instance_id, current_step_id) AS step_count,
				ROW_NUMBER() OVER (PARTITION BY instance_id, current_step_id ORDER BY updated_at DESC, id ASC) AS newest
			FROM work_items WHERE instance_id IN (` + placeholders(len(instanceIDs)) + `)
		) counted WHERE newest = 1 ORDER BY instance_id, current_step_id`, appendStrings(nil, instanceIDs), true
}
