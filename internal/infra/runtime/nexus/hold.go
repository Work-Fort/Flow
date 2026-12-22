// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

// HoldVM holds a VM (POST /v1/vms/{id}/hold). Holding a held VM returns its
// current hold.
func (d *Driver) HoldVM(ctx context.Context, vmID string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error) {
	var out nexusv1.VmHold
	if err := d.protoCall(ctx, http.MethodPost, vmID, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReleaseVM releases a VM's hold (DELETE /v1/vms/{id}/hold). A stale
// generation is refused by Nexus with 409.
func (d *Driver) ReleaseVM(ctx context.Context, vmID string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error) {
	var out nexusv1.VmHold
	if err := d.protoCall(ctx, http.MethodDelete, vmID, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (d *Driver) protoCall(ctx context.Context, method, vmID string, body, out proto.Message) error {
	node := d.resolveVMNode(domain.RuntimeHandle{ID: vmID})
	if node == "" {
		node = d.primaryNode()
	}
	path := "/v1/vms/" + url.PathEscape(vmID) + "/hold"
	buf, err := wire.Marshal(body)
	if err != nil {
		return fmt.Errorf("nexus %s %s: marshal: %w", method, path, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, nodeURL(node, path), bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.do(req)
	if err != nil {
		return fmt.Errorf("nexus %s %s: %w", method, path, transportError{err: err})
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return d.statusErr(resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return err
	}
	return wire.Unmarshal(b, out)
}
