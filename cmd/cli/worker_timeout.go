// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// parseWorkerTimeout reads a duration such as 2h or 90m, or unlimited or 0, and
// returns its seconds, 0 for unlimited.
func parseWorkerTimeout(s string) (uint32, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "unlimited" || s == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		return 0, fmt.Errorf("%q is not a duration such as 2h or 90m, or unlimited", s)
	case d < 0:
		return 0, fmt.Errorf("%q is negative; use unlimited for no limit", s)
	case d%time.Second != 0:
		return 0, fmt.Errorf("%q is not in whole seconds", s)
	case d/time.Second > math.MaxUint32:
		return 0, fmt.Errorf("%q is too long; use unlimited for no limit", s)
	}
	return uint32(d / time.Second), nil
}

// formatWorkerTimeout writes seconds as the web UI does: 1 hour 30 minutes.
func formatWorkerTimeout(seconds uint32) string {
	if seconds == 0 {
		return "Unlimited"
	}
	var parts []string
	for _, u := range []struct {
		n    uint32
		name string
	}{{seconds / 3600, "hour"}, {seconds / 60 % 60, "minute"}, {seconds % 60, "second"}} {
		switch u.n {
		case 0:
		case 1:
			parts = append(parts, "1 "+u.name)
		default:
			parts = append(parts, fmt.Sprintf("%d %ss", u.n, u.name))
		}
	}
	return strings.Join(parts, " ")
}

const instanceWorkerTimeoutHelp = "How long a run of the instance's workers may take: a duration such as 2h or 90m, unlimited, or inherit for the runtime setting. " +
	"Sets max_duration_sec in the runtime config and leaves the rest of it as it is"

// withWorkerTimeout returns configs with value as max_duration_sec of the runtime
// config. Everything else in them stays as it is. An instance without a runtime
// config has no workers, and a timeout is no reason to give it some.
func withWorkerTimeout(configs []integrationConfigVM, value string) ([]integrationConfigVM, error) {
	const flag = "--worker-timeout"
	var set json.RawMessage
	if !strings.EqualFold(strings.TrimSpace(value), "inherit") {
		seconds, err := parseWorkerTimeout(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w, or inherit", flag, err)
		}
		set = fmt.Appendf(nil, "%d", seconds)
	}
	out, found := append([]integrationConfigVM(nil), configs...), false
	for i, c := range out {
		if !strings.EqualFold(c.AdapterType, "runtime") {
			continue
		}
		found = true
		fields := map[string]json.RawMessage{}
		if len(c.Config) > 0 {
			if err := json.Unmarshal(c.Config, &fields); err != nil {
				return nil, fmt.Errorf("%s: the runtime config is not an object: %w", flag, err)
			}
		}
		if fields == nil { // null
			fields = map[string]json.RawMessage{}
		}
		delete(fields, "max_duration_sec")
		if set != nil {
			fields["max_duration_sec"] = set
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		out[i].Config = raw
	}
	if !found {
		return nil, errors.New(flag + ": the instance has no runtime config, so it has no workers; add one with --configs")
	}
	return out, nil
}
