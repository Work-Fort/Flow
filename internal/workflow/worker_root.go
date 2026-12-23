// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// CheckInstanceWorkerRoot refuses a runtime config whose allow_root or
// allow_root_reason has the wrong type, or that sets only one of them.
func (s *Service) CheckInstanceWorkerRoot(configs []domain.IntegrationConfig) error {
	for _, ic := range configs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(ic.Config, &raw) != nil {
			continue
		}
		var root domain.WorkerRoot
		if err := json.Unmarshal(ic.Config, &root); err != nil {
			return fmt.Errorf("%w: runtime config: allow_root must be true or false and allow_root_reason a string", domain.ErrValidation)
		}
		if err := root.Validate(); err != nil {
			return fmt.Errorf("runtime config: %w", err)
		}
	}
	return nil
}
