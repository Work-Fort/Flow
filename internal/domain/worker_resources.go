// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// WorkerResources says which projects may use which runtime shares and drives
// for their workers. Shares and drives are each unlimited until one is listed;
// from then on, a project may only use those listed for it. The nil value
// allows everything.
type WorkerResources struct {
	// Project IDs by name; nil when that kind is not limited. A share name
	// "<parent>/*" stands for every account folder of that parent share.
	shares, drives map[string][]string
	defaultShares  []string
}

// ProjectIDPrefix starts every project ID.
const ProjectIDPrefix = "prj_"

// LooksLikeProjectID reports whether s has the form of a project ID. Policy
// rules and other settings read such a value as an ID, so no project may be
// given a name like this.
func LooksLikeProjectID(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), ProjectIDPrefix)
}

// InstanceIDPrefix starts every workflow instance ID, and no instance key.
const InstanceIDPrefix = "ins_"

// LooksLikeInstanceID reports whether s has the form of an instance ID.
func LooksLikeInstanceID(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), InstanceIDPrefix)
}

var projectIDPattern = regexp.MustCompile(`^prj_[A-Za-z0-9_-]+$`)

// ParseWorkerResources reads a comma-separated list of share:<name>=<project ID>
// and drive:<name>=<project ID> entries. It returns nil for a blank list.
// The share name <parent>/* allows every account folder of a parent share, but
// not the parent itself. defaultShares stay allowed for every project unless
// they are listed.
func ParseWorkerResources(raw string, defaultShares []string) (*WorkerResources, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	r := &WorkerResources{defaultShares: defaultShares}
	for entry := range strings.SplitSeq(raw, ",") {
		if err := r.add(strings.TrimSpace(entry)); err != nil {
			return nil, fmt.Errorf("entry %q: %w", strings.TrimSpace(entry), err)
		}
	}
	return r, nil
}

func (r *WorkerResources) add(entry string) error {
	resource, project, ok := strings.Cut(entry, "=")
	kind, name, ok2 := strings.Cut(resource, ":")
	if !ok || !ok2 {
		return errors.New("want share:<name>=<project ID> or drive:<name>=<project ID>")
	}
	name, project = strings.TrimSpace(name), strings.TrimSpace(project)
	if name == "" || strings.ContainsAny(name, " \t\r\n") {
		return errors.New("the name must not be empty or contain spaces")
	}
	if !projectIDPattern.MatchString(project) {
		return fmt.Errorf("%q is not a project ID (prj_...); names are not accepted because they can change", project)
	}
	var list *map[string][]string
	switch strings.TrimSpace(kind) {
	case "share":
		if parent, _ := strings.CutSuffix(name, "/*"); strings.Contains(parent, "*") || parent == "" {
			return errors.New("* may only stand for all folders of a share, as in share:<name>/*=<project ID>")
		}
		list = &r.shares
	case "drive":
		list = &r.drives
	default:
		return fmt.Errorf("unknown kind %q (want share or drive)", kind)
	}
	if *list == nil {
		*list = map[string][]string{}
	}
	(*list)[name] = append((*list)[name], project)
	return nil
}

// LimitsDrives reports whether projects may only use the drives listed for them.
func (r *WorkerResources) LimitsDrives() bool { return r != nil && r.drives != nil }

// CheckShare returns ErrPermissionDenied if the project may not use the share.
func (r *WorkerResources) CheckShare(projectID, name string) error {
	if r == nil || r.shares == nil {
		return nil
	}
	if strings.Contains(name, "*") {
		return resourceRefused("share", name) // an entry's pattern, not a share
	}
	projects, listed := r.shares[name]
	if parent, folder, ok := strings.Cut(name, "/"); ok && ValidCredentialRef(folder) {
		all, any := r.shares[parent+"/*"]
		projects, listed = slices.Concat(projects, all), listed || any
	}
	if slices.Contains(projects, projectID) {
		return nil
	}
	if !listed && slices.Contains(r.defaultShares, name) {
		return nil
	}
	return resourceRefused("share", name)
}

// CheckDrive is CheckShare for a drive. ref is the name or ID that the project
// gave; the error shows it instead of name, which the project may not know.
func (r *WorkerResources) CheckDrive(projectID, name, ref string) error {
	if !r.LimitsDrives() || slices.Contains(r.drives[name], projectID) {
		return nil
	}
	return resourceRefused("drive", ref)
}

// resourceRefused does not say who may use the resource.
func resourceRefused(kind, name string) error {
	return fmt.Errorf("%s %q is not allowed for this project's workers: %w", kind, name, ErrPermissionDenied)
}
