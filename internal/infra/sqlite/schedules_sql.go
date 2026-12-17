// SPDX-License-Identifier: Apache-2.0
package sqlite

// q returns query as is: SQLite takes ? placeholders.
func q(query string) string { return query }
