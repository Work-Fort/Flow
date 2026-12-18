// SPDX-License-Identifier: Apache-2.0
package sqlite

// forUpdate locks selected rows where the backend supports it; SQLite
// transactions take the write lock up front (_txlock=immediate).
const forUpdate = ""
