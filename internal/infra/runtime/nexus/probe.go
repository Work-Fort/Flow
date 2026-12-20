// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

var _ domain.RuntimeProber = (*Driver)(nil)

// ProbeNodes implements domain.RuntimeProber. It asks all nodes at once.
func (d *Driver) ProbeNodes(ctx context.Context) (up, total int, err error) {
	errs := make([]error, len(d.nodes))
	var wg sync.WaitGroup
	for i, node := range d.nodes {
		wg.Go(func() {
			if err := svcclient.ProbeHealth(ctx, d.http, node); err != nil {
				errs[i] = fmt.Errorf("nexus node %s: %w", node, err)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err == nil {
			up++
		}
	}
	return up, len(d.nodes), errors.Join(errs...)
}
