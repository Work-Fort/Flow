// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// An agent's container gets its image, account, provider and settings when it
// is created. A stopped one that was created from something else than the agent
// should run now is therefore replaced at the next start. Its volumes stay.

// labelFingerprint says what an agent's container was created from.
const labelFingerprint = "dev.workfort.agent-fingerprint"

// moveRunnerDataLimit bounds the copy of an old container's runner data.
const moveRunnerDataLimit = 10 * time.Minute

// agentChooser returns the containers that an agent could get, best first.
type agentChooser = func(context.Context) ([]domain.AgentContainerSpec, error)

// flowAgent reports whether Flow created c for agentID. Only such a container
// may be removed.
func (c agentContainer) flowAgent(agentID string) bool {
	return c.Config.Labels[labelLocal] == "1" && c.Config.Labels[labelAgent] == agentID
}

// AgentContainerState implements domain.AgentRuntime.
func (d *Driver) AgentContainerState(ctx context.Context, agentID string) (domain.AgentContainerState, error) {
	if !workItemIDRe.MatchString(agentID) {
		return domain.AgentContainerNone, nil // no container can have this name
	}
	c, err := d.findAgentContainer(ctx, agentID)
	switch {
	case err != nil:
		return "", err
	case c == nil:
		return domain.AgentContainerNone, nil
	case c.State.Running:
		return domain.AgentContainerRunning, nil
	}
	return domain.AgentContainerStopped, nil
}

// agentFingerprint identifies what spec's container is created from: the
// request to the engine (image, env, mounts, limits, account), the image that
// its name stands for now, the provider's generation, which changes with its key,
// and the network settings without passwords. Of the secret files only the paths count, never the contents.
func (d *Driver) agentFingerprint(spec domain.AgentContainerSpec, imageID string) (string, error) {
	in := struct {
		Body               createContainerBody
		ImageID            string
		ProviderID         string
		ProviderGeneration int64
		Network            string
		SecretPaths        []string
	}{Network: spec.NetworkSettings, Body: d.agentBody(spec), ImageID: imageID, ProviderID: spec.AgentProviderID, ProviderGeneration: spec.AgentProviderGeneration}
	for _, f := range spec.Secrets {
		in.SecretPaths = append(in.SecretPaths, f.Path)
	}
	if d.cfg.ModelCredentialsFile != "" {
		in.SecretPaths = append(in.SecretPaths, d.cfg.ModelCredentialsPath)
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "", fmt.Errorf("fingerprint of agent %s: %w", spec.AgentID, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// checkChosenAgent checks one of the containers chosen for base's agent.
func (d *Driver) checkChosenAgent(base, spec domain.AgentContainerSpec) error {
	if spec.AgentID != base.AgentID || spec.StateVolume != base.StateVolume || spec.SecretsVolume != base.SecretsVolume {
		return fmt.Errorf("the chosen container is not the one of %s: %w", base.AgentID, domain.ErrValidation)
	}
	return d.checkAgentSpec(spec)
}

// nextAgentSpecs drops the specs before the first whose account is signed in,
// and reports whether c was created from that one.
func (d *Driver) nextAgentSpecs(ctx context.Context, c *agentContainer, base domain.AgentContainerSpec, specs []domain.AgentContainerSpec) (next []domain.AgentContainerSpec, current bool, err error) {
	missing := &domain.AccountSignInError{}
	for i, spec := range specs {
		if err := d.checkChosenAgent(base, spec); err != nil {
			return nil, false, err
		}
		if a := spec.Account; a != nil {
			if slices.Contains(missing.Accounts, a.CredentialRef) {
				continue
			}
			ok, err := d.AccountSignedIn(ctx, spec.Image, *a)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				missing.Accounts = append(missing.Accounts, a.CredentialRef)
				continue
			}
		}
		imageID, _, err := d.inspectImage(ctx, spec.Image)
		if err != nil {
			return nil, false, err
		}
		want, err := d.agentFingerprint(spec, imageID)
		if err != nil {
			return nil, false, err
		}
		return specs[i:], c.Config.Labels[labelFingerprint] == want, nil
	}
	if len(missing.Accounts) == 0 {
		return nil, false, fmt.Errorf("no account to start %s on: %w", base.AgentID, domain.ErrValidation)
	}
	return nil, false, missing
}

// removeStaleAgent removes an agent's stopped container for good. Keeping it
// until the new one runs would not help: each service revokes all of the agent's
// keys at once, so the old container could not work any more.
func (d *Driver) removeStaleAgent(ctx context.Context, c *agentContainer, spec domain.AgentContainerSpec) error {
	if err := d.moveRunnerData(ctx, c, spec); err != nil {
		return fmt.Errorf("keep the runner data of agent %s: %w", spec.AgentID, err)
	}
	// Without force, so that the engine refuses if someone has started it. v=1
	// only drops anonymous volumes.
	if err := d.engine.delete(ctx, "/containers/"+c.ID, url.Values{"v": {"1"}}); err != nil && !errors.Is(err, domain.ErrNotFound) {
		// Not wrapped as it is: a conflict here is not about the name.
		return fmt.Errorf("remove the outdated container of agent %s: %v: %w", spec.AgentID, err, domain.ErrRuntimeUnavailable)
	}
	log.Info("outdated agent container removed; it is created again", "agent", spec.AgentID, "container", c.ID, "image", spec.Image)
	return nil
}

// moveRunnerData copies the runner's data out of a container that an older Flow
// created without a volume for it. It goes through a container that is never
// started, since the engine has no call to write to a volume. The old container
// is only read, so a failed copy can be repeated.
func (d *Driver) moveRunnerData(ctx context.Context, c *agentContainer, spec domain.AgentContainerSpec) error {
	volume := runnerDataVolume(spec.AgentID)
	var skip []string // what other volumes hold, such as a provider's sign-in
	for _, m := range c.Mounts {
		if m.Destination == runnerDataMount && m.Name == volume {
			return nil
		}
		if strings.HasPrefix(m.Destination, runnerDataMount+"/") {
			skip = append(skip, m.Destination)
		}
	}
	if c.Config.Labels[labelCandidate] != "" {
		// Copies of an account's sign-in, which the runner makes again.
		for _, s := range signInCopies {
			skip = append(skip, s.file)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, moveRunnerDataLimit)
	defer cancel()
	from, err := d.engine.stream(ctx, http.MethodGet, "/containers/"+c.ID+"/archive", url.Values{"path": {runnerDataMount}}, "", nil)
	if errors.Is(err, domain.ErrNotFound) {
		return nil // the image has no such folder
	}
	if err != nil {
		return err
	}
	defer from.Body.Close()

	name := "workfort-runner-data-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil) // the sweep of provider tests removes leftovers
	defer d.cleanUpTest(ctx, name, false)
	id, err := d.createContainer(ctx, name, d.baseBody(domain.WorkerSpec{NetworkID: spec.NetworkID}, spec.Image, nil,
		[]mount{{Type: "volume", Source: volume, Target: runnerDataMount}},
		map[string]string{labelLocal: "1", labelProviderTest: name}))
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	pr, pw := io.Pipe()
	defer pr.Close() // ends the goroutine if the engine stops reading
	go func() { pw.CloseWithError(filterTar(pw, from.Body, skip)) }()
	to, err := d.engine.stream(ctx, http.MethodPut, "/containers/"+id+"/archive", url.Values{"path": {"/"}}, "application/x-tar", pr)
	if err != nil {
		return err
	}
	log.Info("runner data moved from the agent's old container to its volume", "agent", spec.AgentID, "volume", volume)
	return to.Body.Close()
}

// filterTar copies a tar that is rooted at /, without the paths in skip and
// what is below them.
func filterTar(w io.Writer, r io.Reader, skip []string) error {
	tr, tw := tar.NewReader(r), tar.NewWriter(w)
	skipped := func(name string) bool {
		name = path.Join("/", name)
		return slices.ContainsFunc(skip, func(s string) bool { return within(name, s) })
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return err
		}
		if skipped(h.Name) || (h.Typeflag == tar.TypeLink && skipped(h.Linkname)) {
			continue
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}
