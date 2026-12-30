// SPDX-License-Identifier: Apache-2.0
package domain

// Audit events of Flow's own part of a provisioning run. AgentID is the person
// it was done for; the payload also names the service that called.
const (
	AuditEventProvisionedCreated AuditEventType = "provisioned_resource_created"
	AuditEventProvisionedRemoved AuditEventType = "provisioned_resource_removed"
	// AuditEventProvisioningRefused records a call that was not allowed.
	AuditEventProvisioningRefused AuditEventType = "provisioning_call_refused"
)

// Audit events of setup grants. AgentID is the administrator, or the person of the
// call that a grant was issued for.
const (
	AuditEventSetupGrantsEnabled   AuditEventType = "setup_grants_enabled"
	AuditEventSetupGrantsDisabled  AuditEventType = "setup_grants_disabled"
	AuditEventSetupGrantsSuspended AuditEventType = "setup_grants_suspended"
	AuditEventSetupGrantIssued     AuditEventType = "setup_grant_issued"
	AuditEventSetupGrantsRevoked   AuditEventType = "setup_grants_revoked"
)
