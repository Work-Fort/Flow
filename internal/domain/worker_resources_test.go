// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseWorkerResources_Malformed(t *testing.T) {
	for _, raw := range []string{
		"media", "media=prj_a", "share:media", "share:=prj_a", "share:media=", "disk:media=prj_a", ":media=prj_a",
		"share:media=showrunner", "share:media=prj_", "share:media=prj_a=prj_b", "share:media=prj_a prj_b",
		"share:me dia=prj_a", "share:media=prj_a;drive:d=prj_a", "share:media=prj_a,", ",",
	} {
		if r, err := ParseWorkerResources(raw, nil); err == nil {
			t.Errorf("%q accepted: %+v", raw, r)
		}
	}
	if r, err := ParseWorkerResources(" \n", nil); r != nil || err != nil {
		t.Errorf("blank = %+v, %v", r, err)
	}
}

func TestWorkerResources(t *testing.T) {
	defaults := []string{"auth", "auth-special"}
	for _, tc := range []struct {
		name, raw, kind, resource, project string
		allowed                            bool
	}{
		{"no limits", "", "drive", "x", "prj_a", true},
		{"listed", "drive:x=prj_a", "drive", "x", "prj_a", true},
		{"other project", "drive:x=prj_a", "drive", "x", "prj_b", false},
		{"no project", "drive:x=prj_a", "drive", "x", "", false},
		{"unlisted drive", "drive:x=prj_a", "drive", "y", "prj_a", false},
		{"several projects", " drive:x=prj_a , drive:x=prj_b ", "drive", "x", "prj_b", true},
		{"case differs", "drive:x=prj_a", "drive", "X", "prj_a", false},
		{"drives do not limit shares", "drive:x=prj_a", "share", "y", "prj_b", true},
		{"shares do not limit drives", "share:x=prj_a", "drive", "y", "prj_b", true},
		{"listed share", "share:x=prj_a", "share", "x", "prj_a", true},
		{"unlisted share", "share:x=prj_a", "share", "y", "prj_a", false},
		{"unlisted default share", "share:x=prj_a", "share", "auth", "prj_b", true},
		{"listed default share", "share:auth-special=prj_a", "share", "auth-special", "prj_b", false},
	} {
		r, err := ParseWorkerResources(tc.raw, defaults)
		if err != nil {
			t.Fatal(err)
		}
		if tc.kind == "share" {
			err = r.CheckShare(tc.project, tc.resource)
		} else {
			err = r.CheckDrive(tc.project, tc.resource, tc.resource)
		}
		if (err == nil) != tc.allowed {
			t.Errorf("%s: err = %v, want allowed %v", tc.name, err, tc.allowed)
		}
		if err != nil && (!errors.Is(err, ErrPermissionDenied) || !strings.Contains(err.Error(), tc.resource) || strings.Contains(err.Error(), "prj_")) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}
