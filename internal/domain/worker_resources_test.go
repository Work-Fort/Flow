// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseWorkerResourceProjects(t *testing.T) {
	for _, raw := range []string{
		"media", "media=prj_a", "share:media", "share:=prj_a", "share:media=", "disk:media=prj_a", ":media=prj_a",
		"share:media=showrunner", "share:media=prj_", "share:media=prj_a=prj_b", "share:media=prj_a prj_b",
		"share:me dia=prj_a", "share:media=prj_a;drive:d=prj_a", "share:media=prj_a,", ",",
		"share:*=prj_a", "share:/*=prj_a", "share:auth/a*=prj_a", "share:a*/*=prj_a", "share:auth*=prj_a", "drive:a/*=prj_a",
	} {
		if p, err := ParseWorkerResourceProjects(raw); err == nil {
			t.Errorf("%q accepted: %+v", raw, p)
		}
	}
	if p, err := ParseWorkerResourceProjects(" \n"); p != nil || err != nil {
		t.Errorf("blank = %+v, %v", p, err)
	}

	p, err := ParseWorkerResourceProjects(" drive:x=prj_a , drive:x=prj_b,share:auth/*=prj_a")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ref, project string
		want         bool
	}{
		{"drive:x", "prj_a", true}, {"drive:x", "prj_b", true}, {"drive:x", "prj_c", false}, {"drive:x", "", false}, {"drive:y", "prj_a", false},
		{"share:auth/acct", "prj_a", true}, {"share:auth/acct", "prj_b", false}, {"share:auth", "prj_a", false}, {"share:auth/..", "prj_a", false},
	} {
		ref, err := ParseWorkerResourceRef(tc.ref)
		if err != nil || p.Lists(ref, tc.project) != tc.want {
			t.Errorf("%s for %q: want %v (%v)", tc.ref, tc.project, tc.want, err)
		}
	}
	var unset WorkerResourceProjects
	if !p.Limits(WorkerResourceDrive) || !p.Limits(WorkerResourceShare) || unset.Limits(WorkerResourceDrive) {
		t.Error("wrong Limits")
	}
}

func TestWorkerResources(t *testing.T) {
	insA, insB := WorkerResourceOwner{WorkerResourceOwnerInstance, "ins_a"}, WorkerResourceOwner{WorkerResourceOwnerInstance, "ins_b"}
	prjA, prjB := WorkerResourceOwner{WorkerResourceOwnerProject, "prj_a"}, WorkerResourceOwner{WorkerResourceOwnerProject, "prj_b"}
	type owners = []WorkerResourceOwner
	type records = map[string]owners
	defaults := []string{"auth", "auth-special"}
	// The checked instance is ins_a of project prj_a.
	for _, tc := range []struct {
		name     string
		recorded records
		resource string
		allowed  bool
		atCreate bool // allowed with AllowUnowned
	}{
		{"nothing recorded", nil, "drive:x", false, true},
		{"nothing recorded, share", nil, "share:x", false, true},
		{"own", records{"drive:x": {insA}}, "drive:x", true, true},
		{"of its project", records{"drive:x": {prjA}}, "drive:x", true, true},
		{"of another instance of its project", records{"drive:x": {insB}}, "drive:x", false, false},
		{"of another project", records{"drive:x": {prjB}}, "drive:x", false, false},
		{"shared", records{"drive:x": {insB, insA}}, "drive:x", true, true},
		{"unowned", records{"drive:x": {}}, "drive:x", false, true},
		{"owner kinds are not mixed up", records{"drive:x": {{WorkerResourceOwnerProject, "ins_a"}, {WorkerResourceOwnerInstance, "prj_a"}}}, "drive:x", false, false},
		{"case differs", records{"drive:x": {insA}}, "drive:X", false, true},
		{"a share of the same name", records{"drive:x": {insA}}, "share:x", false, true},
		{"own share", records{"share:x": {insA}}, "share:x", true, true},
		{"default share", nil, "share:auth", true, true},
		{"recorded default share", records{"share:auth": {insB}}, "share:auth", false, false},
		{"unowned default share", records{"share:auth": {}}, "share:auth", false, true},
		{"folder, by *", records{"share:p/*": {insA}}, "share:p/acct", true, true},
		{"folder, by name", records{"share:p/acct": {insA}}, "share:p/acct", true, true},
		{"folder, by name beside *", records{"share:p/*": {insB}, "share:p/acct": {insA}}, "share:p/acct", true, true},
		{"folder, * of another instance", records{"share:p/*": {insB}}, "share:p/acct", false, false},
		{"folder, bare parent", records{"share:p": {insA}}, "share:p/acct", false, true},
		{"folder, bare default parent", nil, "share:auth/acct", false, true},
		{"* is not the parent", records{"share:p/*": {insA}}, "share:p", false, true},
		{"* is not a share", records{"share:p/*": {insA}}, "share:p/*", false, false},
		{"* does not leave the parent", records{"share:p/*": {insA}}, "share:p/..", false, true},
		{"* is one level", records{"share:p/*": {insA}}, "share:p/a/b", false, true},
	} {
		var list []*WorkerResource
		for name, o := range tc.recorded {
			ref, err := ParseWorkerResourceRef(name)
			if err != nil {
				t.Fatal(err)
			}
			list = append(list, &WorkerResource{WorkerResourceRef: ref, Owners: o})
		}
		check := func(r *WorkerResources) error {
			kind, name, _ := strings.Cut(tc.resource, ":")
			if kind == "share" {
				return r.CheckShare(name)
			}
			return r.CheckDrive(name, name)
		}
		r := NewWorkerResources("ins_a", "prj_a", list, defaults)
		err := check(r)
		if (err == nil) != tc.allowed {
			t.Errorf("%s: err = %v, want allowed %v", tc.name, err, tc.allowed)
		}
		if err != nil && (!errors.Is(err, ErrPermissionDenied) || strings.Contains(err.Error(), "ins_") || strings.Contains(err.Error(), "prj_")) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if err := check(r.AllowUnowned()); (err == nil) != tc.atCreate {
			t.Errorf("%s: for a new instance: err = %v, want allowed %v", tc.name, err, tc.atCreate)
		}
		if check(UnlimitedWorkerResources()) != nil || check(nil) == nil {
			t.Errorf("%s: want unlimited to allow and nil to refuse it", tc.name)
		}
	}

	// An instance without a project owns nothing through an empty ID.
	r := NewWorkerResources("ins_a", "", []*WorkerResource{{WorkerResourceRef: WorkerResourceRef{WorkerResourceDrive, "x"}, Owners: owners{{WorkerResourceOwnerProject, ""}}}}, nil)
	if r.CheckDrive("x", "x") == nil {
		t.Error("an empty project ID matched")
	}
}
