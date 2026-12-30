// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"errors"
	"fmt"
)

// SecretFile is a file for one run of a worker that nobody may read back: not
// through the runtime's API, and not from Flow. Its content is for the launcher
// only, so printing or marshaling a SecretFile leaves the content out.
type SecretFile struct {
	// Name is the file's name in the runtime's directory of secret files
	// (/run/nexus/secrets on Nexus).
	Name     string
	Content  []byte
	Mode     uint32 // permission bits
	UID, GID uint32
}

func (f SecretFile) String() string {
	return fmt.Sprintf("secret file %s (%#o %d:%d)", f.Name, f.Mode, f.UID, f.GID)
}

// Format prints String for every verb, so that none shows the content.
func (f SecretFile) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, f.String()) }

// MarshalJSON leaves the content out.
func (f SecretFile) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"name": f.Name, "mode": f.Mode, "uid": f.UID, "gid": f.GID})
}

// ErrSecretFilesRefused means that the runtime would not start the worker with
// its secret files: it does not support them, or could not deliver them. The
// worker was not started, and may be started without them.
var ErrSecretFilesRefused = errors.New("the runtime refused the worker's secret files")

// SecretFileLauncher is an optional WorkerLauncher extension for runtimes that
// deliver WorkerSpec.SecretFiles.
type SecretFileLauncher interface {
	DeliversSecretFiles() bool
}
