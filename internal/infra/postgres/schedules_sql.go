// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"strconv"
	"strings"
)

// q numbers the ? placeholders of query for Postgres ($1, $2, ...). The
// queries it is used on have no ? in string literals.
func q(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
