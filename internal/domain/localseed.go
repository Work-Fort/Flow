// SPDX-License-Identifier: Apache-2.0
package domain

// LocalWorkerRole is the policy group of worker keys in seeded local mode.
const LocalWorkerRole = "local-worker"

const redacted = "[redacted]"

// Secret is a credential Flow must keep in plaintext because it sends it to
// another service. It formats, logs and marshals as a placeholder; call Reveal
// for the value.
type Secret string

// Reveal returns the plaintext.
func (s Secret) Reveal() string { return string(s) }

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LocalPeer is outbound access to another service in local mode.
type LocalPeer struct {
	// BaseURL is the prefix of the service's /v1/api-keys.
	BaseURL      string
	AdminKey     Secret
	WorkerScopes []string
}

// LocalSettings are the sign-in settings and peers a local seed delivered.
type LocalSettings struct {
	OIDCIssuer   string
	OIDCJWKSURL  string
	OIDCAudience string
	OIDCClientID string
	Peers        map[string]LocalPeer
	// Workers are the names the seed gave the local-worker role besides
	// LocalWorkerPrincipalPrefix ones. Read from the seed's policy revision,
	// not stored with the settings.
	Workers []string
}

// LocalSeed is everything the first start in local mode stores.
type LocalSeed struct {
	Policy   *PolicyRevision // revision 1
	Audit    *AuditEvent
	Keys     []*APIKey
	Settings LocalSettings
}
