// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Work-Fort/Flow/internal/domain"
)

// HasTag is the condition that a work item has a tag; its argument is
// TagPattern of the tag. The quotes of the stored JSON strings delimit it.
const HasTag = `tags LIKE ?`

// TagPattern returns the argument of HasTag. Tags hold no LIKE wildcards.
func TagPattern(tag string) string { return `%"` + tag + `"%` }

// TagSetCountSQL selects each distinct set of tags of an instance's items and
// how many items have it, for CountTags.
const TagSetCountSQL = `SELECT tags, COUNT(*) FROM work_items WHERE instance_id = ? AND tags <> '[]' GROUP BY tags`

// EncodeTags returns the stored form of tags.
func EncodeTags(tags []string) string {
	if len(tags) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(tags) // strings always marshal
	return string(b)
}

// DecodeTags reads the stored form of tags; no tags are nil.
func DecodeTags(text string) ([]string, error) {
	if text == "" || text == "[]" {
		return nil, nil
	}
	var tags []string
	if err := json.Unmarshal([]byte(text), &tags); err != nil {
		return nil, fmt.Errorf("decode tags: %w", err)
	}
	return tags, nil
}

// CountTags reads and closes the rows of TagSetCountSQL and returns how many
// items have each tag, the most used first, then by name.
func CountTags(rows *sql.Rows) ([]domain.TagCount, error) {
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var text string
		var n int
		if err := rows.Scan(&text, &n); err != nil {
			return nil, fmt.Errorf("scan tags: %w", err)
		}
		tags, err := DecodeTags(text)
		if err != nil {
			return nil, err
		}
		for _, tag := range tags {
			counts[tag] += n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count tags: %w", err)
	}
	out := make([]domain.TagCount, 0, len(counts))
	for tag, n := range counts {
		out = append(out, domain.TagCount{Tag: tag, Count: n})
	}
	slices.SortFunc(out, func(a, b domain.TagCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Tag, b.Tag))
	})
	return out, nil
}
