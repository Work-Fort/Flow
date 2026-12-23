// SPDX-License-Identifier: Apache-2.0
package schedules

import "context"

// ScheduledItemID exposes scheduledItemID to the tests.
var ScheduledItemID = scheduledItemID

// RecoverStarts is what Run does first after a restart.
func (s *Service) RecoverStarts(ctx context.Context) { s.recoverStarts(ctx) }
