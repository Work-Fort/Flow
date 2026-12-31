// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// ToolVMSpec is the tool VM of one worker attempt: a second VM, without any
// credential, in which the worker's runner runs the agent's tools. It has no
// fields for shares, secret files or an environment on purpose.
type ToolVMSpec struct {
	WorkItemID string
	InstanceID string
	// AttemptID is the spawn attempt of the worker (WorkerSpec.SpawnAttemptID).
	AttemptID string
	// NodeURL is the node of the worker, which gets the tool VM too.
	NodeURL string
	Image   string
	// DependencyDrive is attached read-only (empty: none). Resources has to allow it.
	DependencyDrive string
	Resources       *WorkerResources
	Cores           int
	MemoryMiB       int
	// RootSize is also the size of the scratch drive.
	RootSize       string
	NetworkID      string
	MaxDurationSec int
	StoppedTTLSec  int
	// User is a numeric UID or UID:GID, never root. Empty is the image's, which
	// the runtime refuses if it is root.
	User string
	// Recorded is the item's tool VM as Flow last recorded it, or zero.
	Recorded ToolVMRecord
	// Made is called once the VM and its drive exist, before the VM first gets the
	// drive, also for a VM that was found. An error ends the call.
	Made func(ToolVM) error
}

// ToolVMRecord is what Flow keeps of a tool VM: the immutable IDs by which it and its
// scratch drive are removed.
type ToolVMRecord struct{ VMID, DriveID string }

// ToolVMRef names what RemoveToolVM removes.
type ToolVMRef struct {
	WorkItemID string
	NodeURL    string
	// AttemptID is the worker's last attempt, if known. Its scratch drive goes even
	// if no tool VM was recorded.
	AttemptID string
	Recorded  ToolVMRecord
}

// ToolVMAttemptKey stands for an attempt in the runtime, where others may read it:
// it names the attempt without telling its ID.
func ToolVMAttemptKey(attemptID string) string {
	sum := sha256.Sum256([]byte("flow-tool-vm:" + attemptID))
	return hex.EncodeToString(sum[:16])
}

// ToolVM is a tool VM as the runtime has it.
type ToolVM struct {
	VMID   string `json:"vm_id,omitempty"`
	VMName string `json:"vm_name"`
	Node   string `json:"node,omitempty"`
	State  string `json:"state"`
	// DriveID is the scratch drive, if the call was about it.
	DriveID string `json:"-"`
	// The VM's hold in the runtime. HoldID is the ID that whoever holds it gave.
	Held           bool   `json:"-"`
	HoldID         string `json:"-"`
	HoldGeneration uint32 `json:"-"`
}

// ToolVMGrant is a tool VM with the right to exec in it, and nowhere else.
type ToolVMGrant struct {
	ToolVM
	// Token is a SECRET that only the worker may get. It is never logged or stored.
	Token     string `json:"-"`
	ExpiresAt time.Time
}

// ToolVMLauncher is an optional WorkerLauncher extension for runtimes that can run
// the tools of a worker in a VM of their own. Callers serialize the calls for one
// work item.
type ToolVMLauncher interface {
	// EnsureToolVM creates and starts the attempt's tool VM, or finds it, and
	// returns it with a new token. All earlier tokens of the VM end first. A tool VM
	// of another attempt is removed. An attempt gets only one: ErrInvalidState if
	// its VM was removed.
	EnsureToolVM(ctx context.Context, spec ToolVMSpec) (*ToolVMGrant, error)
	// InspectToolVM returns ErrNotFound if the item has no tool VM.
	InspectToolVM(ctx context.Context, workItemID, nodeURL string) (*ToolVM, error)
	// HoldToolVM revokes all tokens of the item's tool VM, holds the VM in the runtime,
	// which keeps it and its scratch drive also past stopped_ttl_sec, and stops it.
	// It can be repeated.
	// It returns ErrNotFound if the item has no tool VM.
	HoldToolVM(ctx context.Context, workItemID, nodeURL, holdID, reason string) error
	// ReleaseToolVM ends the hold that vm, from InspectToolVM, has, and starts the VM.
	ReleaseToolVM(ctx context.Context, vm ToolVM) error
	// RemoveToolVM revokes all tokens of the item's tool VM, and then removes it and
	// its scratch drive, held or not. It returns the VM, or nil if there was none,
	// which is no error. It leaves alone what only has the name of either.
	RemoveToolVM(ctx context.Context, ref ToolVMRef) (*ToolVM, error)
}
