// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxKeyLength is the longest key Flow accepts.
const MaxKeyLength = 63

// keyPattern is the shape of a key: lowercase letters, digits, "-" and "_",
// starting with a letter or digit.
var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ValidateKey reports whether key may name a declared object (a project,
// vocabulary, template or instance). Keys are the stable identity that config
// files use; Flow keeps assigning IDs.
func ValidateKey(key string) error {
	if len(key) > MaxKeyLength || !keyPattern.MatchString(key) {
		return fmt.Errorf("%w: key %q must be 1-%d lowercase letters, digits, '-' or '_', starting with a letter or digit",
			ErrValidation, key, MaxKeyLength)
	}
	return nil
}

// KeyFromName derives a key from a display name: lowercased, with every run
// of other characters turned into "-". A name with nothing usable in it gives
// fallback. The result leaves room for a numeric suffix (see KeyCandidate).
func KeyFromName(name, fallback string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	key := strings.TrimLeft(b.String(), "_")
	if len(key) > MaxKeyLength-8 {
		key = strings.TrimRight(key[:MaxKeyLength-8], "-_")
	}
	if key == "" {
		return fallback
	}
	return key
}

// KeyCandidate returns the n-th key to try for base: base itself for n < 2,
// then base-2, base-3, and so on.
func KeyCandidate(base string, n int) string {
	if n < 2 {
		return base
	}
	return base + "-" + strconv.Itoa(n)
}
