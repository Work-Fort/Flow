// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// secretsRoot holds every secret delivered to a worker; keysDir holds its
// service keys, one file per service.
const (
	secretsRoot = domain.WorkerSecretsDir
	keysDir     = secretsRoot + "/keys"
)

// KeyMinter issues and revokes one service's keys for a worker identity.
type KeyMinter interface {
	// Service names the service; it is also the key's file name.
	Service() string
	// Mint creates a key for principal, whose worker runs runtime (one of the
	// runtime constants), and returns its plaintext.
	Mint(ctx context.Context, principal, runtime string) (string, error)
	// Revoke revokes every key of principal. Having none is not an error.
	Revoke(ctx context.Context, principal string) error
}

// Agent runtimes of a worker, as Hive names them.
const (
	runtimeACP    = "acp"    // adjutant-acp
	runtimeNative = "native" // adjutant-native, which API-key providers need
)

// workerRuntime is adjutant-native for API-key providers and Hive's native
// accounts. Sign-in providers and Hive's login accounts run the vendor's CLI
// under adjutant-acp, like workers without a provider.
func workerRuntime(spec domain.WorkerSpec) string {
	return agentRuntime(spec.AgentProvider, spec.SignIn, spec.Account)
}

func agentRuntime(provider string, signIn *domain.WorkerSignIn, account *domain.WorkerAccount) string {
	if account != nil {
		return accountRuntime(account)
	}
	if provider != "" && signIn == nil {
		return runtimeNative
	}
	return runtimeACP
}

// keyPath is where a worker finds its key of a service.
func keyPath(service string) string { return path.Join(keysDir, service) }

// workerPrincipal is the identity a work item's worker uses on every service.
func workerPrincipal(workItemID string) string { return domain.LocalWorkerPrincipal(workItemID) }

type secretFile struct {
	path string // absolute, below secretsRoot
	data []byte
}

func specSecrets(spec domain.WorkerSpec) []secretFile {
	files := make([]secretFile, 0, len(spec.Secrets))
	for _, f := range spec.Secrets {
		files = append(files, secretFile{path: f.Path, data: []byte(f.Data.Reveal())})
	}
	return files
}

func (d *Driver) mintKeys(ctx context.Context, spec domain.WorkerSpec) ([]secretFile, error) {
	return d.mintKeysFor(ctx, workerPrincipal(spec.WorkItemID), workerRuntime(spec))
}

// mintKeysFor mints one key per minter for principal, whose agent runs runtime.
func (d *Driver) mintKeysFor(ctx context.Context, principal, runtime string) ([]secretFile, error) {
	files := make([]secretFile, 0, len(d.cfg.Minters))
	for _, m := range d.cfg.Minters {
		key, err := m.Mint(ctx, principal, runtime)
		if err != nil {
			return nil, fmt.Errorf("mint %s key for %s: %w", m.Service(), principal, err)
		}
		files = append(files, secretFile{path: keyPath(m.Service()), data: []byte(key)})
	}
	return files, nil
}

func (d *Driver) revokeKeys(ctx context.Context, workItemID string) error {
	return d.revokeKeysOf(ctx, workerPrincipal(workItemID))
}

// revokeKeysOf revokes every key of principal on every minter's service.
func (d *Driver) revokeKeysOf(ctx context.Context, principal string) error {
	var errs []error
	for _, m := range d.cfg.Minters {
		if err := m.Revoke(ctx, principal); err != nil {
			errs = append(errs, fmt.Errorf("revoke %s keys of %s: %w", m.Service(), principal, err))
		}
	}
	return errors.Join(errs...)
}

// secretArchive builds a tar, rooted at /, of the files (0400) and their
// parent directories from secretsRoot down (0700), all owned by user.
//
// If the image starts as root, what is below secretsRoot belongs to root
// instead, with files 0444 and directories 0755: the runner and the tools are
// different users without a common group. Both must read the secrets, and the
// runner must not read files that tools can change. A secret for the runner
// alone would need runnerUID, 0400 and a directory of its own (0700).
//
// The tar also holds ownedDirs, which are mount points: the engine gives the
// volumes mounted there to user (runnerStateMount to the runner's own user)
// without reading or changing what is in them.
func secretArchive(files []secretFile, ownedDirs []string, user imageUser) ([]byte, error) {
	secretUID, secretGID, secretDirMode, secretMode := user.uid, user.gid, int64(0o700), int64(0o400)
	if user.startsAsRoot {
		secretUID, secretGID, secretDirMode, secretMode = 0, 0, 0o755, 0o444
	}
	dirs := map[string]bool{}
	for _, f := range files {
		for dir := path.Dir(f.path); strings.HasPrefix(dir, secretsRoot); dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	// Sorted order puts each directory before its children.
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeDir, Name: strings.TrimPrefix(dir, "/") + "/",
			Mode: secretDirMode, Uid: secretUID, Gid: secretGID, ModTime: now,
		}); err != nil {
			return nil, err
		}
	}
	// Given in mount order, which puts each volume before those inside it.
	for _, dir := range ownedDirs {
		mode, uid, gid := int64(signInDirMode), user.uid, user.gid
		switch dir {
		case runnerDataMount:
			mode = runnerDataMode
		case runnerStateMount:
			// Whatever the image's user: only such a runner uses it, and Podman
			// does not change the owner again once an agent moves to its image.
			mode, uid, gid = runnerStateMode, runnerUID, runnerGID
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeDir, Name: strings.TrimPrefix(dir, "/") + "/",
			Mode: mode, Uid: uid, Gid: gid, ModTime: now,
		}); err != nil {
			return nil, err
		}
	}
	for _, f := range files {
		mode, uid, gid := secretMode, secretUID, secretGID
		if !strings.HasPrefix(f.path, secretsRoot+"/") {
			// Not a secret but a note in the agent's own data (markSignInCopy).
			mode, uid, gid = 0o400, user.uid, user.gid
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: strings.TrimPrefix(f.path, "/"), Size: int64(len(f.data)),
			Mode: mode, Uid: uid, Gid: gid, ModTime: now,
		}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
