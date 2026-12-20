// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

var _ domain.AccountLauncher = (*Driver)(nil)

// The routing candidate and the account (credential_ref) that a worker runs on.
const (
	labelCandidate = "dev.workfort.candidate"
	labelAccount   = "dev.workfort.account"
)

// pathStatHeader is the engine's answer to a HEAD of a container's archive:
// base64-encoded JSON about the file.
const pathStatHeader = "X-Docker-Container-Path-Stat"

// The settings that name the two keeper folders.
const (
	authKeeperFlag  = "--local-auth-keeper-dir"
	loginKeeperFlag = "--local-login-keeper-dir"
)

// UsesAccounts implements domain.AccountLauncher.
func (d *Driver) UsesAccounts() bool { return d.cfg.AuthKeeperDir != "" || d.cfg.LoginKeeperDir != "" }

// keeperDir returns the parent folder of a kind's accounts, and the setting
// that names it. The other folder is never looked at.
func (d *Driver) keeperDir(kind domain.AccountKind) (dir, flag string) {
	if kind.Login {
		return d.cfg.LoginKeeperDir, loginKeeperFlag
	}
	return d.cfg.AuthKeeperDir, authKeeperFlag
}

// AccountSetting implements domain.AccountLauncher.
func (d *Driver) AccountSetting(kind domain.AccountKind) (string, bool) {
	dir, flag := d.keeperDir(kind)
	return flag, dir != ""
}

// checkKeeperDir accepts only a clean absolute path of a real folder.
func checkKeeperDir(flag, dir string) error {
	if dir != "" && (!path.IsAbs(dir) || path.Clean(dir) != dir || dir == "/") {
		return fmt.Errorf("%s %q must be a clean absolute path on the host: %w", flag, dir, domain.ErrValidation)
	}
	return nil
}

// within reports whether dir is parent or lies below it. Whole path elements
// are compared: /a/keeper2 is not inside /a/keeper.
func within(dir, parent string) bool {
	return dir == parent || parent == "/" || strings.HasPrefix(dir, parent+"/")
}

// checkKeeperDirs checks both folders, and that neither contains the other, so
// that the programs of one keeper cannot be given the other's sign-ins.
func checkKeeperDirs(auth, login string) error {
	if err := errors.Join(checkKeeperDir(authKeeperFlag, auth), checkKeeperDir(loginKeeperFlag, login)); err != nil {
		return err
	}
	if auth != "" && login != "" && (within(auth, login) || within(login, auth)) {
		return fmt.Errorf("%s %q and %s %q must be separate folders, neither inside the other: %w",
			authKeeperFlag, auth, loginKeeperFlag, login, domain.ErrValidation)
	}
	return nil
}

// accountKind returns the kind of an account whose harness the table knows.
func accountKind(a *domain.WorkerAccount) (domain.AccountKind, error) {
	kind, ok := domain.AccountKindByHarness(a.Harness)
	if !ok {
		return kind, fmt.Errorf("unknown account harness %q: %w", a.Harness, domain.ErrValidation)
	}
	return kind, nil
}

// accountRuntime is the runtime that Hive has to know for an account's worker.
func accountRuntime(a *domain.WorkerAccount) string {
	if kind, err := accountKind(a); err == nil && kind.Login {
		return runtimeACP
	}
	return runtimeNative
}

// checkAccount must pass before accountMount builds a path from an account.
func (d *Driver) checkAccount(a *domain.WorkerAccount) error {
	if a == nil {
		return nil
	}
	kind, err := accountKind(a)
	if err != nil {
		return err
	}
	switch dir, flag := d.keeperDir(kind); {
	case dir == "":
		return fmt.Errorf("%s is not set, and account %q is below it: %w", flag, a.CredentialRef, domain.ErrValidation)
	case !domain.ValidCredentialRef(a.CredentialRef):
		return fmt.Errorf("invalid credential_ref %q: %w", a.CredentialRef, domain.ErrValidation)
	}
	return nil
}

// accountMount mounts one account's folder, never the keeper's whole folder.
// It is a bind mount of the "mount" kind, which fails when the folder does not
// exist; the engine would create it for an entry in HostConfig.Binds. It is the
// folder and not the token file, because the keeper replaces that file. checkAccount
// must have passed.
func (d *Driver) accountMount(a *domain.WorkerAccount) mount {
	kind, _ := accountKind(a)
	dir, _ := d.keeperDir(kind)
	return mount{Type: "bind", Source: path.Join(dir, a.CredentialRef),
		Target: path.Join(domain.AuthShareDir, a.CredentialRef), ReadOnly: true}
}

// checkBinds refuses every bind mount other than a read-only account folder,
// directly below the parent folder for its kind.
func (d *Driver) checkBinds(mounts []mount) error {
	for _, m := range mounts {
		if m.Type == "volume" {
			continue
		}
		ref, ok := path.Base(m.Source), false
		if m.Type == "bind" && m.ReadOnly && domain.ValidCredentialRef(ref) {
			for _, dir := range []string{d.cfg.AuthKeeperDir, d.cfg.LoginKeeperDir} {
				ok = ok || (dir != "" && m == mount{Type: "bind", Source: path.Join(dir, ref),
					Target: path.Join(domain.AuthShareDir, ref), ReadOnly: true})
			}
		}
		if !ok {
			return fmt.Errorf("refusing to mount %q: %w", m.Source, domain.ErrValidation)
		}
	}
	return nil
}

// libpodVersionHeader is in Podman's answers, and never in Docker's.
const libpodVersionHeader = "Libpod-API-Version"

func (d *Driver) isPodman(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, engineRequestTimeout)
	defer cancel()
	resp, err := d.engine.stream(ctx, http.MethodGet, "/_ping", nil, "", nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	return resp.Header.Get(libpodVersionHeader) != "", nil
}

// checkFolderExists fails if the folder of a bind mount is not on the host and
// the engine is Podman. Docker refuses to create a container with such a mount,
// but Podman's Docker API makes the folder. That would belong to root, so the
// keeper could not write the sign-in to it. Podman's own API refuses as well, so it
// is asked with a container that is never started.
func (d *Driver) checkFolderExists(ctx context.Context, image string, m mount) error {
	if podman, err := d.isPodman(ctx); err != nil || !podman {
		return err
	}
	name := "workfort-account-check-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil) // the sweep of provider tests removes leftovers
	defer d.cleanUpTest(ctx, name, false)
	err := d.engine.post(ctx, "/v4.0.0/libpod/containers/create", nil, map[string]any{
		"name": name, "image": image,
		"labels":   map[string]string{labelLocal: "1", labelProviderTest: name},
		"cap_drop": []string{"NET_RAW", "NET_ADMIN"}, "no_new_privileges": true,
		"mounts": []map[string]any{{"type": "bind", "source": m.Source, "destination": m.Target, "options": []string{"ro", "rbind"}}},
	}, nil)
	if err != nil {
		return fmt.Errorf("check folder %s: %w", m.Source, err)
	}
	return nil
}

// accountError turns an engine error about a missing account folder into an
// AccountSignInError. Docker reports it when the container is created, Podman in
// checkFolderExists, or when the container starts if the folder went away since.
// All name the folder.
func (d *Driver) accountError(a *domain.WorkerAccount, err error) error {
	if a == nil || err == nil {
		return err
	}
	msg, folder := strings.ToLower(err.Error()), d.accountMount(a).Source
	if !strings.Contains(msg, strings.ToLower(folder)) ||
		(!strings.Contains(msg, "does not exist") && !strings.Contains(msg, "no such file or directory")) {
		return err
	}
	log.Warn("the account's sign-in folder does not exist on the host", "account", a.CredentialRef, "folder", folder, "err", err)
	return &domain.AccountSignInError{Accounts: []string{a.CredentialRef}}
}

// checkSignedIn returns an AccountSignInError if the account of a created
// container has no sign-in file, or none that is newer than the rejected one. It asks
// the engine about the token file and never reads it. When the engine cannot
// say, a first try goes ahead, since the worker finds out by itself, but an
// account that was rejected before is not tried again.
func (d *Driver) checkSignedIn(ctx context.Context, containerID string, a *domain.WorkerAccount) error {
	if a == nil {
		return nil
	}
	notSignedIn := &domain.AccountSignInError{Accounts: []string{a.CredentialRef}}
	kind, err := accountKind(a)
	if err != nil {
		return err
	}
	st, err := d.statFile(ctx, containerID, path.Join(domain.AuthShareDir, a.CredentialRef, kind.File))
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return notSignedIn
	case err != nil:
		log.Warn("the engine did not say whether the account is signed in", "account", a.CredentialRef, "rejected_before", !a.RejectedAt.IsZero(), "err", err)
		if a.RejectedAt.IsZero() {
			return nil
		}
		return notSignedIn
	case st.Size == 0, !a.RejectedAt.IsZero() && !st.Mtime.After(a.RejectedAt):
		return notSignedIn
	}
	return nil
}

type fileStat struct {
	Size  int64     `json:"size"`
	Mtime time.Time `json:"mtime"`
}

// statFile returns the metadata of a file in a container, which need not run.
func (d *Driver) statFile(ctx context.Context, containerID, file string) (fileStat, error) {
	ctx, cancel := context.WithTimeout(ctx, engineRequestTimeout)
	defer cancel()
	resp, err := d.engine.stream(ctx, http.MethodHead, "/containers/"+containerID+"/archive", url.Values{"path": {file}}, "", nil)
	if err != nil {
		return fileStat{}, err
	}
	defer resp.Body.Close()
	var st fileStat
	raw, err := base64.StdEncoding.DecodeString(resp.Header.Get(pathStatHeader))
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err != nil {
		return fileStat{}, fmt.Errorf("decode %s: %w", pathStatHeader, err)
	}
	return st, nil
}

// AccountSignedIn implements domain.AccountLauncher with a container that is
// created to look at the account's folder and never started.
func (d *Driver) AccountSignedIn(ctx context.Context, image string, account domain.WorkerAccount) (bool, error) {
	if err := d.checkAccount(&account); err != nil {
		return false, err
	}
	name := "workfort-account-check-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil) // the sweep of provider tests removes leftovers
	defer d.cleanUpTest(ctx, name, false)
	body := d.baseBody(domain.WorkerSpec{}, image, nil, []mount{d.accountMount(&account)},
		map[string]string{labelLocal: "1", labelProviderTest: name})
	id, err := d.createContainer(ctx, name, body)
	if err == nil {
		err = d.checkSignedIn(ctx, id, &account)
	} else {
		err = d.accountError(&account, err)
	}
	var signIn *domain.AccountSignInError
	if errors.As(err, &signIn) {
		return false, nil
	}
	return err == nil, err
}

// startOnAccount mints principal's keys, asks choose for the specs to try, and
// starts the first whose account is signed in. An account that is not is tried
// once, even if several specs use it. If none starts, the keys are revoked.
func startOnAccount[S any](ctx context.Context, d *Driver, principal string, choose func(context.Context) ([]S, error),
	runtimeOf func(S) string, accountOf func(S) *domain.WorkerAccount, start func(S, []secretFile) (string, error)) (id string, used S, err error) {
	defer func() {
		if err == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if rerr := d.revokeKeysOf(cctx, principal); rerr != nil {
			err = fmt.Errorf("%w (rollback also failed: %v)", err, rerr)
		}
	}()
	// Most accounts need adjutant-native; others are minted again below.
	runtime := runtimeNative
	keys, err := d.mintKeysFor(ctx, principal, runtime)
	if err != nil {
		return "", used, err
	}
	specs, err := choose(ctx)
	if err != nil {
		return "", used, err
	}
	missing := &domain.AccountSignInError{}
	for _, spec := range specs {
		if a := accountOf(spec); a != nil && slices.Contains(missing.Accounts, a.CredentialRef) {
			continue
		}
		if rt := runtimeOf(spec); rt != runtime {
			// Hive has to know the runtime that is really used.
			if err = d.revokeKeysOf(ctx, principal); err != nil {
				return "", used, err
			}
			if keys, err = d.mintKeysFor(ctx, principal, rt); err != nil {
				return "", used, err
			}
			runtime = rt
		}
		id, err = start(spec, keys)
		var signIn *domain.AccountSignInError
		if errors.As(err, &signIn) {
			log.Info("account skipped; it needs a sign-in", "principal", principal, "accounts", signIn.Accounts)
			missing.Accounts = append(missing.Accounts, signIn.Accounts...)
			continue
		}
		return id, spec, err
	}
	if len(missing.Accounts) == 0 {
		return "", used, fmt.Errorf("no account to start %s on: %w", principal, domain.ErrValidation)
	}
	return "", used, missing
}

// SpawnWorkerWithAccount implements domain.AccountLauncher.
func (d *Driver) SpawnWorkerWithAccount(ctx context.Context, base domain.WorkerSpec, choose func(context.Context) ([]domain.WorkerSpec, error)) (domain.WorkerHandle, domain.WorkerSpec, error) {
	used := base
	h, err := d.spawn(ctx, base, func(ctx context.Context) (string, error) {
		id, spec, err := startOnAccount(ctx, d, workerPrincipal(base.WorkItemID), choose, workerRuntime,
			func(spec domain.WorkerSpec) *domain.WorkerAccount { return spec.Account },
			func(spec domain.WorkerSpec, keys []secretFile) (string, error) {
				if spec.WorkItemID != base.WorkItemID || spec.KeepWorkspace != base.KeepWorkspace {
					return "", fmt.Errorf("the chosen worker is not the one of %s: %w", base.WorkItemID, domain.ErrValidation)
				}
				if err := d.checkSpec(spec); err != nil {
					return "", err
				}
				image, err := d.workerImage(spec)
				if err != nil {
					return "", err
				}
				return d.launch(ctx, spec, image, keys)
			})
		if err == nil {
			used = spec
		}
		return id, err
	})
	return h, used, err
}

// CreateAgentWithAccount implements domain.AccountLauncher.
func (d *Driver) CreateAgentWithAccount(ctx context.Context, base domain.AgentContainerSpec, choose func(context.Context) ([]domain.AgentContainerSpec, error)) (domain.WakeAgentResult, error) {
	return d.createAgent(ctx, base, func(ctx context.Context) (string, error) {
		id, _, err := startOnAccount(ctx, d, base.AgentID, choose,
			func(spec domain.AgentContainerSpec) string {
				return agentRuntime(spec.AgentProvider, spec.SignIn, spec.Account)
			},
			func(spec domain.AgentContainerSpec) *domain.WorkerAccount { return spec.Account },
			func(spec domain.AgentContainerSpec, keys []secretFile) (string, error) {
				if spec.AgentID != base.AgentID || spec.StateVolume != base.StateVolume || spec.SecretsVolume != base.SecretsVolume {
					return "", fmt.Errorf("the chosen container is not the one of %s: %w", base.AgentID, domain.ErrValidation)
				}
				if err := d.checkAgentSpec(spec); err != nil {
					return "", err
				}
				return d.launchAgent(ctx, spec, keys)
			})
		return id, err
	})
}
