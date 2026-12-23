// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"testing"
	"time"
)

func TestItemDueAt(t *testing.T) {
	noon := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for fields, want := range map[string]time.Time{
		`{"due_at":"2026-12-29T12:00:00Z"}`:        noon,
		`{"due_at":" 2026-12-29T06:00:00-06:00 "}`: noon,
		`{"due_at":"2026-12-29T12:00:00.000Z"}`:    noon,
		`{"due_at":"2026-12-29"}`:                  noon.Add(-12 * time.Hour),
		`{"due_at":"2026-12-29T12:00:00"}`:         {},
		`{"due_at":"next week"}`:                   {},
		`{"due_at":""}`:                            {},
		`{"due_at":1798545600}`:                    {},
		`{"due_at":null}`:                          {},
		`{}`:                                       {},
		`not json`:                                 {},
		``:                                         {},
	} {
		got, ok := ItemDueAt([]byte(fields))
		if !got.Equal(want) || ok == want.IsZero() {
			t.Errorf("%s = %v, %v; want %v", fields, got, ok, want)
		}
	}
}
