// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// digest hashes the parts so that no two lists of parts share an input.
func digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
