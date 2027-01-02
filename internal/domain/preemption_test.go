// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"strings"
	"testing"
)

func TestWorkerPreempted(t *testing.T) {
	for reason, want := range map[string]bool{
		"preempted": true, "Interrupted": true, "cloud_interrupted": true,
		"": false, "crashed": false, "stopped": false, "oom_killed": false, "cloud_lost": false, "interrupted system call": false,
	} {
		if got := WorkerPreempted(reason); got != want {
			t.Errorf("WorkerPreempted(%q) = %v", reason, got)
		}
	}
}

func TestVerifyCheckpoint(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	valid := CheckpointReceipt{Status: "pushed", WorkItemID: "wi_1", Branch: "wip/wi_1", CommitSHA: sha, SavedAt: "2027-01-02T10:00:00Z"}
	with := func(change func(*CheckpointReceipt)) *CheckpointReceipt {
		r := valid
		change(&r)
		return &r
	}
	for name, tc := range map[string]struct {
		r    *CheckpointReceipt
		want CheckpointStatus
	}{
		"pushed":         {&valid, CheckpointPushed},
		"clean":          {with(func(r *CheckpointReceipt) { r.Status = "clean" }), CheckpointClean},
		"failed":         {with(func(r *CheckpointReceipt) { r.Status = "failed" }), CheckpointFailed},
		"none":           {nil, CheckpointUnverified},
		"empty":          {&CheckpointReceipt{}, CheckpointUnverified},
		"unknown status": {with(func(r *CheckpointReceipt) { r.Status = "saved" }), CheckpointUnverified},
		"short SHA":      {with(func(r *CheckpointReceipt) { r.CommitSHA = sha[:12] }), CheckpointUnverified},
		"no hex":         {with(func(r *CheckpointReceipt) { r.CommitSHA = "z" + sha[1:] }), CheckpointUnverified},
		"no branch":      {with(func(r *CheckpointReceipt) { r.Branch = "" }), CheckpointUnverified},
		"option branch":  {with(func(r *CheckpointReceipt) { r.Branch = "--upload-pack=x" }), CheckpointUnverified},
		"shell branch":   {with(func(r *CheckpointReceipt) { r.Branch = "x$(id)" }), CheckpointUnverified},
		"other item":     {with(func(r *CheckpointReceipt) { r.WorkItemID = "wi_2" }), CheckpointUnverified},
		"no item":        {with(func(r *CheckpointReceipt) { r.WorkItemID = "" }), CheckpointUnverified},
	} {
		c := VerifyCheckpoint(tc.r, "wi_1")
		saved := tc.want == CheckpointPushed
		if c.Status != tc.want || (c.CommitSHA != "") != saved || (c.Branch != "") != saved || (c.RecoveryPoint() != nil) != saved {
			t.Errorf("%s: %+v, want %s", name, c, tc.want)
		}
		if (c.Reason != "") != (tc.want == CheckpointFailed || tc.want == CheckpointUnverified) {
			t.Errorf("%s: reason %q", name, c.Reason)
		}
	}
}
