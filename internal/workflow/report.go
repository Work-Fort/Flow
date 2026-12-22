// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/tracescrub"
)

// MaxReportBytes is the largest report a transition may carry (16 KiB).
const MaxReportBytes = 16 << 10

// ErrReportTooLarge refuses a transition whose report is over MaxReportBytes.
var ErrReportTooLarge = errors.New("report is too large")

// CleanReport checks a transition report's size and redacts the secret shapes
// the trace scrubber knows. A blank report is stored as "". The report body is
// never logged.
func CleanReport(report string) (string, error) {
	if len(report) > MaxReportBytes {
		return "", fmt.Errorf("%w: %d bytes, at most %d", ErrReportTooLarge, len(report), MaxReportBytes)
	}
	if strings.TrimSpace(report) == "" {
		return "", nil
	}
	return tracescrub.Text(report, nil), nil
}
