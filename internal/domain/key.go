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

// idPrefixes are the prefixes of the IDs Flow assigns. A key may not start
// with one: wherever a reference may be an ID or a key, an ID wins, so such a
// key could clash with an ID and never be looked up.
var idPrefixes = []string{
	"ae_", "apr_", "bot_", "ext_", "flk_", "hk_", "ic_", "ih_", "ins_", "polr_",
	"prj_", "prv_", "rm_", "stp_", "th_", "tpl_", "tr_", "trn_", "voc_", "wf_", "wi_",
}

// ValidateKey reports whether key may name a declared object (a project,
// vocabulary, template or instance). Keys are the stable identity that config
// files use; Flow keeps assigning IDs.
func ValidateKey(key string) error {
	if len(key) > MaxKeyLength || !keyPattern.MatchString(key) {
		return fmt.Errorf("%w: key %q must be 1-%d lowercase letters, digits, '-' or '_', starting with a letter or digit",
			ErrValidation, key, MaxKeyLength)
	}
	for _, p := range idPrefixes {
		if strings.HasPrefix(key, p) {
			return fmt.Errorf("%w: key %q must not start with %q, which Flow uses for IDs", ErrValidation, key, p)
		}
	}
	return nil
}

// KeyFromName derives a key from a display name: lowercased, with every run
// of other characters turned into "-". A name with nothing usable in it gives
// fallback, and so does a name whose key would not be valid (one that looks
// like an ID, see ValidateKey). The result leaves room for a numeric suffix
// (see KeyCandidate).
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
	key := strings.TrimLeft(b.String(), "-_")
	if len(key) > MaxKeyLength-8 {
		key = strings.TrimRight(key[:MaxKeyLength-8], "-_")
	}
	if key == "" || ValidateKey(key) != nil {
		return fallback
	}
	return key
}

// DeriveKey returns the key for an object named name that has none: the key
// derived from its name (see KeyFromName), with the first numeric suffix that
// taken reports free. The result is always a valid key, or an error if
// fallback is not one.
func DeriveKey(name, fallback string, taken func(string) bool) (string, error) {
	base := KeyFromName(name, fallback)
	for n := 1; ; n++ {
		c := KeyCandidate(base, n)
		if err := ValidateKey(c); err != nil {
			return "", err
		}
		if !taken(c) {
			return c, nil
		}
	}
}

// KeyCandidate returns the n-th key to try for base: base itself for n < 2,
// then base-2, base-3, and so on.
func KeyCandidate(base string, n int) string {
	if n < 2 {
		return base
	}
	return base + "-" + strconv.Itoa(n)
}

// BuiltinTemplateKeys are the fixed keys of Flow's built-in templates, by
// template ID. They are the same on every install: when a built-in template is
// seeded, or gets its key on upgrade, a user's template that already holds the
// key is given a suffixed one instead.
var BuiltinTemplateKeys = map[string]string{
	"tpl_builtin_access_request":  "access-request",
	"tpl_builtin_dual_forge_sdlc": "dual-forge-sdlc",
	"tpl_builtin_human_action":    "human-action",
	"tpl_builtin_memory_review":   "memory-review",
}
