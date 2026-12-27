// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
)

// Refusals of a ProvisionedStore.
var (
	// ErrProvisioningKeyUsed: the key was used for another request.
	ErrProvisioningKeyUsed = errors.New("the idempotency key was used for a different request")
	// ErrProvisionedChanged: another key created the resource, or it changed.
	ErrProvisionedChanged = errors.New("the resource changed, or another call created it")
	// ErrProvisionedUsed: the resource is or was used.
	ErrProvisionedUsed = errors.New("the resource is or was used")
)

// ProvisionedKind is what a provisioning call creates.
type ProvisionedKind string

const (
	ProvisionedProject  ProvisionedKind = "project"
	ProvisionedInstance ProvisionedKind = "instance"
)

// ProvisioningKey is the replay key of a provisioning call. All of it counts.
type ProvisioningKey struct {
	// Caller is the authenticated service.
	Caller       string
	ActorIssuer  string
	ActorSubject string
	TeamID       string
	Operation    string
	Key          string
}

// ProvisioningOperation is a keyed call that took effect.
type ProvisioningOperation struct {
	RequestHash string
	ResourceID  string
	// Revision of the resource when it was created.
	Revision int64
	// Response is the original answer as ProtoJSON.
	Response string
}

// ProvisionInput is a keyed create of one project or instance.
type ProvisionInput struct {
	Key           ProvisioningKey
	RequestHash   string
	RunID         string
	HiveProjectID string
	// Project or Instance is set.
	Project  *Project
	Instance *WorkflowInstance
	// HeldAutoStart is the auto_start of the instance's runtime config as JSON,
	// for EnableProvisionedInstance. Empty: none.
	HeldAutoStart string
	// Runtime is the RuntimeDefaults as ProtoJSON, or empty.
	Runtime string
	// MergePolicy is the number of a common.v1.MergePolicy; 0: no policy.
	MergePolicy int32
	// PublicationPolicy is a flow.v1.PublicationPolicy as ProtoJSON, or empty.
	PublicationPolicy string
	// Respond makes the answer once the resource has its key and times.
	Respond func() (string, error)
}

// ConditionalDelete removes a resource that was never used or changed.
type ConditionalDelete struct {
	Key         ProvisioningKey
	RequestHash string
	Kind        ProvisionedKind
	ResourceID  string
	// CreateOperation and CreateKey name the call that created it.
	CreateOperation string
	CreateKey       string
	Revision        int64
}

// ProvisionedStore keeps the projects and instances that provisioning runs
// create.
type ProvisionedStore interface {
	// GetProvisioningOperation returns ErrNotFound for a key that is new.
	GetProvisioningOperation(ctx context.Context, key ProvisioningKey) (*ProvisioningOperation, error)
	// ProvisionResource creates the resource with its key, or returns the
	// original call. ErrProvisioningKeyUsed, or ErrAlreadyExists when the name,
	// key or Hive project is taken.
	ProvisionResource(ctx context.Context, in *ProvisionInput) (op *ProvisioningOperation, created bool, err error)
	// DeleteProvisioned checks and removes in one transaction. alreadyRemoved is
	// true when the resource was gone. ErrProvisioningKeyUsed,
	// ErrProvisionedChanged and ErrProvisionedUsed change nothing.
	DeleteProvisioned(ctx context.Context, in ConditionalDelete) (alreadyRemoved bool, err error)
	// EnableProvisionedInstance puts the held auto_start back. It does nothing
	// the second time. ErrNotFound for an instance that no run created.
	EnableProvisionedInstance(ctx context.Context, instanceID string) error
	// HiveProjectOf returns the Hive project that a Flow project was provisioned
	// for, or "".
	HiveProjectOf(ctx context.Context, projectID string) (string, error)
}
