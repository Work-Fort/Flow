// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/localseed"
)

func localMode() bool { return viperTrimmed("worker-runtime") == workerRuntimeLocal }

// importLocalSeed sets up a database that has no policy yet from --seed-file.
// Outside local mode the file is never touched, and a missing file is not an
// error here: requireLocalPolicy decides whether Flow may start without one.
func importLocalSeed(ctx context.Context, store domain.Store) error {
	path := viperTrimmed("seed-file")
	if !localMode() || path == "" {
		return nil
	}
	ignored := func() { log.Info("seed ignored: already initialized", "path", path) }

	switch _, err := store.GetLatestPolicyRevision(ctx); {
	case err == nil:
		if _, err := os.Lstat(path); err == nil {
			ignored()
		}
		return nil
	case !errors.Is(err, domain.ErrNotFound):
		return fmt.Errorf("check for a stored policy: %w", err)
	}

	seed, err := localseed.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	switch err := store.ImportLocalSeed(ctx, seed); {
	case errors.Is(err, domain.ErrInvalidState): // another import won the race
		ignored()
		return nil
	case err != nil:
		return fmt.Errorf("import seed: %w", err)
	}
	log.Info("seed imported", "path", path, "policy_revision", seed.Policy.Revision, "identity_keys", len(seed.Keys), "peers", len(seed.Settings.Peers))
	return nil
}

// requireLocalPolicy keeps local mode from starting without authorization.
func requireLocalPolicy(active bool) error {
	if !localMode() || active {
		return nil
	}
	return fmt.Errorf("refusing to start: --worker-runtime=local needs an authorization policy, but there is no seed file at %q, no policy in the database, and neither --policy-file nor --bootstrap-admin is set", viperTrimmed("seed-file"))
}

// storedLocalSettings returns what an earlier or the current start imported, or
// nil when there is none or Flow is not in local mode.
func storedLocalSettings(ctx context.Context, store localSettingsStore) (*domain.LocalSettings, error) {
	if !localMode() {
		return nil, nil
	}
	ls, err := store.GetLocalSettings(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The seed always writes revision 1.
	rev, err := store.GetPolicyRevision(ctx, 1)
	if err != nil {
		return nil, fmt.Errorf("read the seed's policy revision: %w", err)
	}
	if ls.Workers, err = localseed.SeededWorkers(rev); err != nil {
		return nil, err
	}
	return ls, nil
}

type localSettingsStore interface {
	domain.LocalSeedStore
	GetPolicyRevision(ctx context.Context, revision int64) (*domain.PolicyRevision, error)
}

// resolveOIDCConfig takes who to trust either wholly from the --oidc-* flags,
// when --oidc-issuer is set, or wholly from the stored settings. An empty
// Issuer disables JWT sign-in.
func resolveOIDCConfig(stored *domain.LocalSettings) flowauth.OIDCConfig {
	cfg := flowauth.OIDCConfig{
		Issuer:      viperTrimmed("oidc-issuer"),
		GroupsClaim: viper.GetString("oidc-groups-claim"),
		CACertPath:  viperTrimmed("oidc-ca-cert"),
		CacheFile:   viperTrimmed("jwks-cache-file"),
		AgentClaim:  viperTrimmed("oidc-agent-claim"),
	}
	switch {
	case cfg.Issuer != "":
		cfg.JWKSURL = viperTrimmed("oidc-jwks-url")
		cfg.ClientID = viperTrimmed("oidc-client-id")
		cfg.Audiences = splitList(viper.GetString("oidc-audiences"))
		cfg.RefsAudiences = splitList(viper.GetString("oidc-refs-audiences"))
	case stored != nil:
		// The explicit JWKS URL also prevents discovery, which would not work:
		// the issuer is the address on the host, not on the container network.
		cfg.Issuer = stored.OIDCIssuer
		cfg.JWKSURL = stored.OIDCJWKSURL
		cfg.ClientID = stored.OIDCClientID
		cfg.Audiences = []string{stored.OIDCAudience}
	}
	return cfg
}

// storedPeer returns the seeded peer for a service unless flags configure that
// service's key minting.
func storedPeer(stored *domain.LocalSettings, service string) (domain.LocalPeer, bool) {
	prefix := "local-" + service
	if stored == nil || viperTrimmed(prefix+"-admin-key") != "" || viperTrimmed(prefix+"-admin-key-file") != "" ||
		len(splitList(viper.GetString(prefix+"-key-scopes"))) > 0 {
		return domain.LocalPeer{}, false
	}
	p, ok := stored.Peers[service]
	return p, ok
}

// seededConnection returns the address and key with which Flow itself reaches a
// service, from the seed. ok is false when --<service>-url is set, because the
// flags then describe the whole connection, or when the seed has no such peer.
func seededConnection(stored *domain.LocalSettings, service string) (rootURL, key string, ok bool) {
	if stored == nil || viperTrimmed(service+"-url") != "" {
		return "", "", false
	}
	p, ok := stored.Peers[service]
	if !ok {
		return "", "", false
	}
	for _, svc := range localKeyServices {
		if svc.name == service {
			return peerRootURL(p, svc.apiPath), p.AdminKey.Reveal(), true
		}
	}
	return "", "", false
}

// peerRootURL is a seeded peer's URL as workers and Flow's own adapters need
// it: without the API path that the seed's base_url includes.
func peerRootURL(p domain.LocalPeer, apiPath string) string {
	return strings.TrimSuffix(strings.TrimRight(p.BaseURL, "/"), apiPath)
}
