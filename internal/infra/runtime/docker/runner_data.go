// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A persistent agent's runner keeps its own data (sessions, its place in the
// chat, messages to retry) at runnerDataMount, in a volume that outlives the
// container. The volume can also hold a copy of the agent's sign-in, so it is a
// secret: it is never a share, and no wake spec can name it.
const (
	runnerDataMount = "/state"
	// runnerStateMount is where runners with a user of their own keep their
	// data, out of reach of the agent's tools. On its first start such a runner
	// copies what it needs from runnerDataMount.
	runnerStateMount = "/var/lib/adjutant/state"
	// labelRunnerData marks both kinds of volume; labelAgent says whose they are.
	labelRunnerData = "dev.workfort.runner-data"
	// runnerDataMode lets other users of the container pass through and not
	// list: newer runners have a user of their own, with a folder in there.
	runnerDataMode  = 0o711
	runnerStateMode = 0o700
	// removeFilesLimit bounds the removal of old sign-in copies.
	removeFilesLimit = time.Minute
)

// runnerDataVolume names the volume. "-state" is the one at the workspace.
func runnerDataVolume(agentID string) string { return agentContainerName(agentID) + "-runner" }

// runnerStateVolume names the volume at runnerStateMount. It does not end in
// "-state", because "<agent>-runner-state" is the workspace of an agent called
// "<agent>-runner".
func runnerStateVolume(agentID string) string { return agentContainerName(agentID) + "-runner-private" }

// runnerDataDirs are the directories whose owner Flow sets: the roots of both
// volumes, and the vendors' folders in runnerDataMount, which the engine would
// otherwise make root's when it mounts a sign-in provider's volume there.
//
// uid is 0 if the image's user is a name that Flow cannot resolve. The folders
// in runnerDataMount then stay as they are: the engine gives a new volume the
// owner and content of the image's own folder.
func runnerDataDirs(uid int) []string {
	if uid == 0 {
		return []string{runnerStateMount}
	}
	dirs := []string{runnerStateMount, runnerDataMount}
	for _, k := range []domain.AgentProviderKind{domain.AgentProviderClaude, domain.AgentProviderAntigravity, domain.AgentProviderGitHubCopilot} {
		if si, ok := k.SignIn(); ok {
			dirs = append(dirs, si.Mount)
		}
	}
	return dirs
}

// signInCopy is a file into which adjutant-acp copies the sign-in of an account
// from a keeper's folder. An agent that signed in by itself has its only
// sign-in in the same file. marker exists if, and only if, Flow knows that the
// file is a copy.
type signInCopy struct{ harness, file, marker string }

// signInCopies has no entry for Copilot, whose token is not copied.
var signInCopies = []signInCopy{
	{"agy", runnerDataMount + "/gemini/antigravity-cli/antigravity-oauth-token", runnerDataMount + "/.workfort-keeper-copy-antigravity"},
	{"claude-agent-acp", runnerDataMount + "/claude/.credentials.json", runnerDataMount + "/.workfort-keeper-copy-claude"},
}

// settleSignInCopies is called with the agent's new container before it starts,
// when no older one is left. It returns the marker to write once the container
// runs, if any.
//   - On adjutant-native, which does not clean up after adjutant-acp, it removes
//     the copies that are known to be a keeper's.
//   - With an account of a keeper, the runner is about to make a copy. A file
//     that is there already and has no marker may be the agent's own sign-in,
//     so it gets none.
//   - Under adjutant-acp without account or provider, the agent may sign in by
//     itself, so what is known about the files no longer holds.
//   - A sign-in provider's volume covers the files, so nothing changes.
func (d *Driver) settleSignInCopies(ctx context.Context, containerID string, spec domain.AgentContainerSpec) (marker string, err error) {
	native := agentRuntime(spec.AgentProvider, spec.SignIn, spec.Account) == runtimeNative
	if !native && spec.SignIn != nil {
		return "", nil
	}
	var copies, markers []string
	for _, c := range signInCopies {
		known, err := d.fileExists(ctx, containerID, c.marker)
		if err != nil {
			return "", err
		}
		switch {
		case known && native:
			copies, markers = append(copies, c.file), append(markers, c.marker)
		case known && spec.Account == nil:
			markers = append(markers, c.marker)
		case !known && spec.Account != nil && spec.Account.Harness == c.harness:
			exists, err := d.fileExists(ctx, containerID, c.file)
			if err != nil {
				return "", err
			}
			if !exists {
				marker = c.marker
			}
		}
	}
	if len(markers) == 0 {
		return marker, nil
	}
	// The markers go last: if the copies cannot be removed, they are still known.
	if err := d.removeRunnerFiles(ctx, spec, append(copies, markers...)); err != nil {
		return "", fmt.Errorf("remove old sign-in copies of %s: %w", spec.AgentID, err)
	}
	if len(copies) > 0 {
		log.Info("removed the sign-in copies of the agent's earlier account", "agent", spec.AgentID, "files", copies)
	}
	return marker, nil
}

// markSignInCopy records in a running container that the runner's copy is a
// keeper's. Without the marker the copy is never removed, which is safe, so a
// failure does not stop the agent. It is not written before the start, because
// Podman only fills an empty volume with the image's content.
func (d *Driver) markSignInCopy(ctx context.Context, containerID, agentID, marker string, uid, gid int) {
	if marker == "" {
		return
	}
	text := []byte("The sign-in copy of this kind came from an account keeper's folder. Flow may remove it when the agent changes accounts.\n")
	if err := d.copyArchive(ctx, containerID, []secretFile{{path: marker, data: text}}, nil, uid, gid); err != nil {
		log.Warn("not recorded that the agent's sign-in is a keeper's copy; it stays when the agent changes accounts", "agent", agentID, "err", err)
	}
}

func (d *Driver) fileExists(ctx context.Context, containerID, file string) (bool, error) {
	_, err := d.statFile(ctx, containerID, file)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for %s: %w", file, err)
	}
	return true, nil
}

// removeRunnerFiles removes files of the agent's runner data volume. The engine
// has no call for that, so a container of the agent's image does it. It mounts
// nothing else, so no sign-in provider's volume can be at the same path.
func (d *Driver) removeRunnerFiles(ctx context.Context, spec domain.AgentContainerSpec, files []string) error {
	name := "workfort-runner-data-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil) // the sweep of provider tests removes leftovers
	defer d.cleanUpTest(ctx, name, false)
	body := d.baseBody(domain.WorkerSpec{NetworkID: spec.NetworkID}, spec.Image, nil,
		[]mount{{Type: "volume", Source: runnerDataVolume(spec.AgentID), Target: runnerDataMount}},
		map[string]string{labelLocal: "1", labelProviderTest: name})
	// Root, because the files belong to the user of the image that made them.
	body.User, body.Entrypoint, body.Cmd = "0:0", []string{"rm"}, append([]string{"-f", "--"}, files...)
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	if err := d.startContainer(ctx, id, nil, nil, 0, 0); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, removeFilesLimit)
	defer cancel()
	code, err := d.waitExit(ctx, id)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("rm exited with code %d: %w", code, domain.ErrRuntimeUnavailable)
	}
	return nil
}
