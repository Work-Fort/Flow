// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/charmbracelet/log"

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

// RemoteDevicesPath lists the connected remote devices with their leases. It
// is the only Nexus answer that has them: VM and job answers do not.
const RemoteDevicesPath = "/v1/remote-devices"

// DeviceLeases returns the leases in Nexus's device list that match.
func DeviceLeases(list *nexusv1.RemoteDeviceList, match func(*nexusv1.RemoteDeviceLease) bool) []domain.RemoteDeviceLease {
	var out []domain.RemoteDeviceLease
	for _, r := range list.GetDevices() {
		lease := r.GetLease()
		if lease == nil || !match(lease) {
			continue
		}
		out = append(out, domain.RemoteDeviceLease{
			DeviceID: r.GetId(), Kind: r.GetKind(), Serial: r.GetSerial(), Owner: r.GetOwner(), Label: r.GetLabel(),
			LeaseID: lease.GetLeaseId(), Endpoint: lease.GetEndpoint(),
			LeasedAt: vmTime(lease.GetLeasedAt()), ExpiresAt: vmTime(lease.GetExpiresAt()),
		})
	}
	return out
}

// deviceListTimeout bounds the read of a worker's leases, which is only for
// the record.
const deviceListTimeout = 10 * time.Second

// vmDeviceLeases reads the leases of a worker VM from its node. When they
// cannot be read, the selectors that were asked for are returned instead: Nexus
// refuses a VM whose devices it cannot lease, so the attach stays on record.
func (d *Driver) vmDeviceLeases(ctx context.Context, node, vmID string, asked []domain.RemoteDeviceSelector) []domain.RemoteDeviceLease {
	ctx, cancel := context.WithTimeout(ctx, deviceListTimeout)
	defer cancel()
	var list nexusv1.RemoteDeviceList
	if err := d.getJSONOn(ctx, node, RemoteDevicesPath, &list); err != nil {
		log.Warn("remote device leases of a worker VM not read", "vm", vmID, "node", node, "err", err)
	}
	leases := DeviceLeases(&list, func(l *nexusv1.RemoteDeviceLease) bool { return l.GetVmId() == vmID })
	if len(leases) == 0 {
		return domain.AskedRemoteDevices(asked)
	}
	return leases
}
