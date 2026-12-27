// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"time"
)

// ErrProvisioningRunChanged is returned for an update of a run that somebody else
// changed since it was read.
var ErrProvisioningRunChanged = errors.New("provisioning run changed")

// ProvisioningPlan is a stored plan to set up a project, bound to the person,
// team, choices and audience that it was made for.
type ProvisioningPlan struct {
	ID           string
	ActorIssuer  string
	ActorSubject string
	TeamID       string
	ChoicesHash  string
	AudienceHash string
	ExpiresAt    time.Time
	// RunID is the run that used the plan up, or empty.
	RunID string
	// Plan is a workfort.flow.v1.PlanProjectResponse as ProtoJSON.
	Plan string
}

// ProvisioningRun is a stored run. Record is the state that the engine keeps.
type ProvisioningRun struct {
	ID              string
	PlanID          string
	ClientRequestID string
	ActorIssuer     string
	ActorSubject    string
	TeamID          string
	CreatedAt       time.Time
	Final           bool
	// Version is the one that was read; an update needs it to be current.
	Version int64
	Record  string
}

// ProvisioningRunQuery selects a person's runs, newest first.
type ProvisioningRunQuery struct {
	ActorIssuer  string
	ActorSubject string
	OpenOnly     bool
	// Before, with BeforeID, continues after the last run of a page.
	Before   time.Time
	BeforeID string
	Limit    int
}

// ProvisioningStore keeps plans and runs.
type ProvisioningStore interface {
	CreateProvisioningPlan(ctx context.Context, p *ProvisioningPlan) error
	GetProvisioningPlan(ctx context.Context, id string) (*ProvisioningPlan, error)
	// StartProvisioningRun records r and uses its plan up in one transaction. It
	// returns ErrAlreadyExists, and stores nothing, if the plan is used up or the
	// person used the client request ID before.
	StartProvisioningRun(ctx context.Context, r *ProvisioningRun) error
	GetProvisioningRun(ctx context.Context, id string) (*ProvisioningRun, error)
	FindProvisioningRun(ctx context.Context, issuer, subject, clientRequestID string) (*ProvisioningRun, error)
	ListProvisioningRuns(ctx context.Context, q ProvisioningRunQuery) ([]*ProvisioningRun, error)
	// ListOpenProvisioningRuns returns the IDs of all runs that are not final.
	ListOpenProvisioningRuns(ctx context.Context) ([]string, error)
	// UpdateProvisioningRun writes Record and Final and raises Version. It
	// returns ErrProvisioningRunChanged if r.Version is not current.
	UpdateProvisioningRun(ctx context.Context, r *ProvisioningRun) error
}

// ProvisioningProgress is a change of a run, for those who may read it.
type ProvisioningProgress struct {
	Run *ProvisioningRun
	// Frame is a workfort.flow.v1.ProjectProvisioningProgressEvent as ProtoJSON.
	Frame []byte
}
