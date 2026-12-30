// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// secretFileBody is an entry of secret_files in a VM create: Nexus puts it at
// /run/nexus/secrets/<name>, and never stores or returns its content.
type secretFileBody struct {
	Name       string `json:"name"`
	ContentB64 string `json:"content_b64"`
	Mode       uint32 `json:"mode"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
}

// DeliversSecretFiles implements domain.SecretFileLauncher.
func (d *Driver) DeliversSecretFiles() bool { return true }

func secretFileBodies(files []domain.SecretFile) []secretFileBody {
	var out []secretFileBody
	for _, f := range files {
		out = append(out, secretFileBody{Name: f.Name, ContentB64: base64.StdEncoding.EncodeToString(f.Content), Mode: f.Mode, UID: f.UID, GID: f.GID})
	}
	return out
}

// secretFilesError replaces an answer of Nexus that is about the secret files
// with ErrSecretFilesRefused. The answer's text is dropped: a validation error
// can quote the request, and so the content of the files. (Nexus names the
// field before it quotes a value, so an answer that was cut short matches too.)
func secretFilesError(err error, files []domain.SecretFile) error {
	if len(files) == 0 || statusCode(err) == 0 {
		return err
	}
	text := err.Error()
	about := strings.Contains(text, "secret_files") || strings.Contains(text, "secret files") || strings.Contains(text, "content_b64")
	for i, f := range secretFileBodies(files) {
		about = about || strings.Contains(text, f.ContentB64) || strings.Contains(text, string(files[i].Content))
	}
	if !about {
		return err
	}
	return fmt.Errorf("nexus http %d: %w", statusCode(err), domain.ErrSecretFilesRefused)
}
