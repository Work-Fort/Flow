// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"time"
)

// RemoteDeviceOwnerRequester is the owner value that stands for the work
// item's requester (its "requester" field). Flow resolves it to the
// requester's OIDC subject before it asks Nexus for the device.
const RemoteDeviceOwnerRequester = "requester"

// RemoteDeviceSelector asks Nexus for a remote device (such as an ADB phone
// on someone's laptop, tunnelled by Scope) for a worker VM or job. Nexus
// resolves it, checks Hive's device:use for the VM's principal and leases the
// device to the VM or job until it stops. Flow keeps no device state.
type RemoteDeviceSelector struct {
	// Kind is the device kind, e.g. "adb".
	Kind string `json:"kind"`
	// Owner is the OIDC subject of the device's owner. In config and work
	// item fields it may be "requester" (RemoteDeviceOwnerRequester); Flow
	// sends the resolved subject.
	Owner string `json:"owner"`
	// Serial picks one of the owner's devices; empty lets Nexus choose.
	Serial string `json:"serial,omitempty"`
}

// AskedRemoteDevices records the selectors a VM or job asked for as leases
// without details, for when Nexus's own cannot be read.
func AskedRemoteDevices(asked []RemoteDeviceSelector) []RemoteDeviceLease {
	out := make([]RemoteDeviceLease, 0, len(asked))
	for _, a := range asked {
		out = append(out, RemoteDeviceLease{Kind: a.Kind, Owner: a.Owner, Serial: a.Serial})
	}
	return out
}

// RemoteDeviceLease is what Nexus answers about a device it leased to a
// worker VM or job. Every field is optional: Flow only records it.
type RemoteDeviceLease struct {
	DeviceID  string     `json:"device_id,omitempty"`
	Kind      string     `json:"kind,omitempty"`
	Serial    string     `json:"serial,omitempty"`
	Owner     string     `json:"owner,omitempty"`
	Label     string     `json:"label,omitempty"`
	LeaseID   string     `json:"lease_id,omitempty"`
	Endpoint  string     `json:"endpoint,omitempty"`
	LeasedAt  *time.Time `json:"leased_at,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Errors of a remote device attach. Nexus answers them on VM or job create.
var (
	// ErrRemoteDeviceBusy (409) means the device is leased to someone else.
	// It is temporary: the start waits and is tried again.
	ErrRemoteDeviceBusy = errors.New("remote device is already leased")
	// ErrRemoteDeviceNotFound (404) means no connected device matches.
	ErrRemoteDeviceNotFound = errors.New("no matching remote device")
	// ErrRemoteDeviceDenied (403) means Hive does not allow the principal to
	// use the device.
	ErrRemoteDeviceDenied = errors.New("remote device use denied")
	// ErrRemoteDeviceOwner means Flow could not resolve a selector's owner
	// to an OIDC subject.
	ErrRemoteDeviceOwner = errors.New("remote device owner cannot be resolved")
)
