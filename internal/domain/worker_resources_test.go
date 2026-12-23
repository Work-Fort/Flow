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

func TestWorkerResources_ProfileShare(t *testing.T) {
	insA, insB := WorkerResourceOwner{WorkerResourceOwnerInstance, "ins_a"}, WorkerResourceOwner{WorkerResourceOwnerInstance, "ins_b"}
	type records = map[string][]WorkerResourceOwner
	for _, tc := range []struct {
		name              string
		recorded          records
		profile           string // the share that Hive names
		share             string // the share that is checked
		allowed, implicit bool
	}{
		{"nothing recorded", nil, "acct", "acct", true, true},
		{"nothing recorded, folder", nil, "p/acct", "p/acct", true, true},
		{"records of others", records{"share:p/other": {insB}, "share:q/*": {insB}, "share:p": {insB}, "drive:acct": {insB}}, "p/acct", "p/acct", true, true},
		{"Hive names none", nil, "", "acct", false, false},
		{"another share", nil, "acct", "media", false, false},
		{"another form of the name", nil, "p/acct", "acct", false, false},
		{"another folder", nil, "p/acct", "p/b", false, false},
		{"the parent", nil, "p/acct", "p", false, false},
		{"a pattern", nil, "p/*", "p/*", false, false},
		{"outside the parent", nil, "p/..", "p/..", false, false},
		{"default share", nil, "auth", "auth", true, false},
		{"own", records{"share:acct": {insA}}, "acct", "acct", true, false},
		{"of another instance", records{"share:acct": {insB}}, "acct", "acct", false, false},
		{"without an owner", records{"share:acct": {}}, "acct", "acct", false, false},
		{"recorded default share", records{"share:auth": {insB}}, "auth", "auth", false, false},
		{"own, recorded without the parent", records{"share:acct": {insA}}, "p/acct", "p/acct", false, false},
		{"of another instance, recorded without the parent", records{"share:acct": {insB}}, "p/acct", "p/acct", false, false},
		{"own, recorded with a parent", records{"share:p/acct": {insA}}, "acct", "acct", false, false},
		{"of another instance, recorded with a parent", records{"share:p/acct": {insB}}, "acct", "acct", false, false},
		{"* of another instance", records{"share:p/*": {insB}}, "p/acct", "p/acct", false, false},
		{"* of another instance, bare", records{"share:p/*": {insB}}, "acct", "acct", false, false},
		{"of another instance, own without the parent", records{"share:p/acct": {insB}, "share:acct": {insA}}, "p/acct", "p/acct", false, false},
		{"* of another instance, own without the parent", records{"share:p/*": {insB}, "share:acct": {insA}}, "p/acct", "p/acct", false, false},
		{"own, of another instance without the parent", records{"share:p/acct": {insA}, "share:acct": {insB}}, "p/acct", "p/acct", true, false},
		{"another parent", records{"share:q/acct": {insB}}, "p/acct", "p/acct", true, true},
	} {
		var list []*WorkerResource
		for name, o := range tc.recorded {
			ref, err := ParseWorkerResourceRef(name)
			if err != nil {
				t.Fatal(err)
			}
			list = append(list, &WorkerResource{WorkerResourceRef: ref, Owners: o})
		}
		base := NewWorkerResources("ins_a", "prj_a", list, []string{"auth"})
		r := base.WithProfileShare(tc.profile)
		if err := r.CheckShare(tc.share); (err == nil) != tc.allowed || err != nil && !errors.Is(err, ErrPermissionDenied) {
			t.Errorf("%s: err = %v, want allowed %v", tc.name, err, tc.allowed)
		}
		if got := r.ImplicitShare(tc.share); got != tc.implicit {
			t.Errorf("%s: implicit = %v", tc.name, got)
		}
		if tc.implicit && base.CheckShare(tc.share) == nil {
			t.Errorf("%s: WithProfileShare changed its receiver", tc.name)
		}
		if r.CheckDrive(tc.share, tc.share) == nil {
			t.Errorf("%s: allowed a drive", tc.name)
		}
	}
	var none *WorkerResources
	if none.WithProfileShare("acct").CheckShare("acct") == nil || none.ImplicitShare("acct") {
		t.Error("nil allows a profile share")
	}
	if u := UnlimitedWorkerResources().WithProfileShare("acct"); u.CheckShare("x") != nil || u.ImplicitShare("acct") {
		t.Error("unlimited changed")
	}
}
