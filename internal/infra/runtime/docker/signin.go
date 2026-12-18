// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

var _ domain.SignInVolumeManager = (*Driver)(nil)

// Labels of sign-in volumes. A sign-in volume carries labelSignIn with the
// provider's ID; a worker's session volumes carry labelSession and
// labelWorkItem, a provider test's labelProviderTest.
const (
	labelSignIn  = "dev.workfort.signin"
	labelSession = "dev.workfort.session"
)

// signInDirMode is the mode of the directories whose owner Flow sets: the
// volumes' roots. What the vendor's CLI creates below is up to it.
const signInDirMode = 0o700

// checkSignIn refuses settings that could mount somewhere unexpected.
func checkSignIn(si *domain.WorkerSignIn) error {
	if si == nil {
		return nil
	}
	if !workItemIDRe.MatchString(si.Volume) {
		return fmt.Errorf("invalid sign-in volume %q: %w", si.Volume, domain.ErrValidation)
	}
	if !path.IsAbs(si.Mount) || path.Clean(si.Mount) != si.Mount || si.Mount == "/" || si.Mount == workspaceMount || strings.HasPrefix(si.Mount, secretsRoot) {
		return fmt.Errorf("invalid sign-in mount %q: %w", si.Mount, domain.ErrValidation)
	}
	for _, sub := range si.IsolatedSubfolders {
		if sub == "" || path.IsAbs(sub) || path.Clean(sub) != sub || strings.HasPrefix(sub, "..") {
			return fmt.Errorf("invalid isolated sign-in subfolder %q: %w", sub, domain.ErrValidation)
		}
	}
	return nil
}

// isolatedVolumeName returns the name of the volume of one isolated subfolder.
func isolatedVolumeName(prefix, sub string) string {
	return prefix + "-" + strings.ReplaceAll(sub, "/", "-")
}

// sessionPrefix starts the names of a worker's session volumes.
func sessionPrefix(workItemID string) string { return "workfort-session-" + workItemID }

// signInMounts returns the mounts of a sign-in, the shared volume before the
// isolated ones that are inside it, and the directories whose owner must be the
// worker's user: the roots of all of them. isolated volumes are named with
// prefix.
func signInMounts(si *domain.WorkerSignIn, prefix string) (mounts []mount, isolated, dirs []string) {
	mounts = []mount{{Type: "volume", Source: si.Volume, Target: si.Mount}}
	dirs = []string{si.Mount}
	for _, sub := range si.IsolatedSubfolders {
		name := isolatedVolumeName(prefix, sub)
		target := path.Join(si.Mount, sub)
		mounts = append(mounts, mount{Type: "volume", Source: name, Target: target})
		isolated = append(isolated, name)
		dirs = append(dirs, target)
	}
	return mounts, isolated, dirs
}

func (d *Driver) createVolume(ctx context.Context, name string, labels map[string]string) error {
	// Creating a volume that exists returns it as it is.
	if err := d.engine.post(ctx, "/volumes/create", nil, createVolumeBody{Name: name, Labels: labels}, nil); err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

// signInVolumeLabels are the labels of providerID's sign-in volume.
func signInVolumeLabels(providerID string) map[string]string {
	return map[string]string{labelLocal: "1", labelSignIn: providerID}
}

// removeVolumesByLabel removes every volume that has all of labels ("key" or
// "key=value"). Finding them by label means that no volume is left behind when
// the subfolders of a sign-in change.
func (d *Driver) removeVolumesByLabel(ctx context.Context, labels ...string) error {
	filters, err := json.Marshal(map[string][]string{"label": labels})
	if err != nil {
		return err
	}
	var found struct {
		Volumes []struct {
			Name string `json:"Name"`
		} `json:"Volumes"`
	}
	if err := d.engine.get(ctx, "/volumes", url.Values{"filters": {string(filters)}}, &found); err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	var errs []error
	for _, v := range found.Volumes {
		errs = append(errs, d.removeVolume(ctx, v.Name))
	}
	return errors.Join(errs...)
}

// removeSessionVolumes removes a worker's session volumes.
func (d *Driver) removeSessionVolumes(ctx context.Context, workItemID string) error {
	return d.removeVolumesByLabel(ctx, labelLocal+"=1", labelSession+"=1", labelWorkItem+"="+workItemID)
}

// CreateSignInVolume implements domain.SignInVolumeManager. The volume's root
// is then made the worker image's: the volume is mounted into a container that
// is created from the image but never started, and the owner set through the
// engine's archive call. That part is best effort, because every worker and test
// sets the owner again, and the image may not be on the engine yet.
func (d *Driver) CreateSignInVolume(ctx context.Context, providerID string, si domain.WorkerSignIn) error {
	if err := checkSignIn(&si); err != nil {
		return err
	}
	if err := d.createVolume(ctx, si.Volume, signInVolumeLabels(providerID)); err != nil {
		return err
	}
	if d.cfg.Image == "" {
		return nil
	}
	if err := d.ownSignInVolume(ctx, si); err != nil {
		log.Warn("sign-in volume not made the worker user's yet; workers do it when they start", "volume", si.Volume, "err", err)
	}
	return nil
}

func (d *Driver) ownSignInVolume(ctx context.Context, si domain.WorkerSignIn) error {
	uid, gid, err := d.imageUser(ctx, d.cfg.Image)
	if err != nil {
		return err
	}
	name := "workfort-signin-init-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil) // the sweep of provider tests removes leftovers
	defer d.cleanUpTest(ctx, name, false)
	body := d.baseBody(domain.WorkerSpec{}, d.cfg.Image, nil,
		[]mount{{Type: "volume", Source: si.Volume, Target: si.Mount}},
		map[string]string{labelLocal: "1", labelProviderTest: name})
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return fmt.Errorf("create container to prepare sign-in volume: %w", err)
	}
	if err := d.copyArchive(ctx, id, nil, []string{si.Mount}, uid, gid); err != nil {
		return fmt.Errorf("prepare sign-in volume: %w", err)
	}
	return nil
}

// CheckSignInVolumeUnused implements domain.SignInVolumeManager. Stopped
// containers count: the engine does not remove a volume they hold.
func (d *Driver) CheckSignInVolumeUnused(ctx context.Context, volume string) error {
	if !workItemIDRe.MatchString(volume) {
		return fmt.Errorf("invalid sign-in volume %q: %w", volume, domain.ErrValidation)
	}
	filters, err := json.Marshal(map[string][]string{"volume": {volume}})
	if err != nil {
		return err
	}
	var users []struct {
		Names []string `json:"Names"`
	}
	if err := d.engine.get(ctx, "/containers/json", url.Values{"all": {"1"}, "filters": {string(filters)}}, &users); err != nil {
		return fmt.Errorf("list containers using %s: %w", volume, err)
	}
	if len(users) > 0 {
		return fmt.Errorf("%w: sign-in volume %s is used by %d container(s); wait for its workers to end", domain.ErrHasDependencies, volume, len(users))
	}
	return nil
}

// RemoveSignInVolume implements domain.SignInVolumeManager.
func (d *Driver) RemoveSignInVolume(ctx context.Context, volume string) error {
	if !workItemIDRe.MatchString(volume) {
		return fmt.Errorf("invalid sign-in volume %q: %w", volume, domain.ErrValidation)
	}
	err := d.engine.delete(ctx, "/volumes/"+volume, nil)
	switch {
	case err == nil, errors.Is(err, domain.ErrNotFound):
		return nil
	case errors.Is(err, domain.ErrInvalidState): // 409: in use
		return fmt.Errorf("%w: sign-in volume %s is in use: %w", domain.ErrHasDependencies, volume, err)
	}
	return fmt.Errorf("remove sign-in volume %s: %w", volume, err)
}

// removeTestVolumes removes the session volumes of a provider test.
func (d *Driver) removeTestVolumes(ctx context.Context, name string) {
	if err := d.removeVolumesByLabel(ctx, labelLocal+"=1", labelProviderTest+"="+name); err != nil {
		log.Warn("provider test volumes not removed; will retry", "test", name, "err", err)
	}
}
