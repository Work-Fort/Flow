// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RemoteDeviceError maps a failed VM or job create that asked for remote
// devices to the remote device errors of the Nexus contract: 409 (already
// leased) is ErrRemoteDeviceBusy, 404 (no matching device)
// ErrRemoteDeviceNotFound and 403 (Hive denied device:use)
// ErrRemoteDeviceDenied. A 403 for the VM quota stays a capacity error, and
// anything else is returned as it is. The device errors replace the generic
// ones (such as ErrNotFound), so that worker placement never takes a missing
// device for a node without VMs.
func RemoteDeviceError(err error) error {
	if err == nil || errors.Is(err, domain.ErrWorkerCapacity) {
		return err
	}
	var target error
	switch statusCode(err) {
	case http.StatusConflict:
		target = domain.ErrRemoteDeviceBusy
	case http.StatusNotFound:
		target = domain.ErrRemoteDeviceNotFound
	case http.StatusForbidden:
		target = domain.ErrRemoteDeviceDenied
	default:
		return err
	}
	return fmt.Errorf("%w: %s", target, err.Error())
}

// ParseRemoteDeviceLeases reads the remote_devices of a Nexus VM or job answer;
// anything it cannot read is no lease.
func ParseRemoteDeviceLeases(raw json.RawMessage) []domain.RemoteDeviceLease {
	if len(raw) == 0 {
		return nil
	}
	var answer []nexusRemoteDevice
	if json.Unmarshal(raw, &answer) != nil || len(answer) == 0 {
		return nil
	}
	return remoteDeviceLeases(answer, nil)
}

// nexusRemoteDevice is a remote device entry of a Nexus VM or job answer.
// Nexus may answer it flat or with a nested lease; both are read.
type nexusRemoteDevice struct {
	ID        string     `json:"id"`
	DeviceID  string     `json:"device_id"`
	Kind      string     `json:"kind"`
	Serial    string     `json:"serial"`
	Owner     string     `json:"owner"`
	Label     string     `json:"label"`
	LeaseID   string     `json:"lease_id"`
	Endpoint  string     `json:"endpoint"`
	LeasedAt  *time.Time `json:"leased_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	Lease     *struct {
		LeaseID   string     `json:"lease_id"`
		Endpoint  string     `json:"endpoint"`
		LeasedAt  *time.Time `json:"leased_at"`
		ExpiresAt *time.Time `json:"expires_at"`
	} `json:"lease"`
}

// remoteDeviceLeases turns Nexus's answer into lease records. When Nexus
// answers none, the selectors that were asked for are recorded instead, so the
// attach is still on record.
func remoteDeviceLeases(answer []nexusRemoteDevice, asked []domain.RemoteDeviceSelector) []domain.RemoteDeviceLease {
	if len(answer) == 0 {
		out := make([]domain.RemoteDeviceLease, 0, len(asked))
		for _, a := range asked {
			out = append(out, domain.RemoteDeviceLease{Kind: a.Kind, Owner: a.Owner, Serial: a.Serial})
		}
		return out
	}
	out := make([]domain.RemoteDeviceLease, 0, len(answer))
	for _, r := range answer {
		l := domain.RemoteDeviceLease{
			DeviceID: r.DeviceID, Kind: r.Kind, Serial: r.Serial, Owner: r.Owner, Label: r.Label,
			LeaseID: r.LeaseID, Endpoint: r.Endpoint, LeasedAt: r.LeasedAt, ExpiresAt: r.ExpiresAt,
		}
		if l.DeviceID == "" {
			l.DeviceID = r.ID
		}
		if r.Lease != nil {
			if l.LeaseID == "" {
				l.LeaseID = r.Lease.LeaseID
			}
			if l.Endpoint == "" {
				l.Endpoint = r.Lease.Endpoint
			}
			if l.LeasedAt == nil {
				l.LeasedAt = r.Lease.LeasedAt
			}
			if l.ExpiresAt == nil {
				l.ExpiresAt = r.Lease.ExpiresAt
			}
		}
		out = append(out, l)
	}
	return out
}

// vmDeviceLeases is remoteDeviceLeases for the answer of a VM call.
func vmDeviceLeases(devices []*nexusv1.RemoteDevice, asked []domain.RemoteDeviceSelector) []domain.RemoteDeviceLease {
	if len(devices) == 0 {
		return remoteDeviceLeases(nil, asked)
	}
	out := make([]domain.RemoteDeviceLease, 0, len(devices))
	for _, r := range devices {
		lease := r.GetLease()
		l := domain.RemoteDeviceLease{
			DeviceID: r.GetId(), Kind: r.GetKind(), Serial: r.GetSerial(), Owner: r.GetOwner(), Label: r.GetLabel(),
			LeaseID: lease.GetLeaseId(), Endpoint: lease.GetEndpoint(),
			LeasedAt: vmTime(lease.GetLeasedAt()), ExpiresAt: vmTime(lease.GetExpiresAt()),
		}
		if l.DeviceID == "" {
			l.DeviceID = lease.GetDeviceId()
		}
		out = append(out, l)
	}
	return out
}
