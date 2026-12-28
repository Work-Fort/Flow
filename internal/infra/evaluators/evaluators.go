// SPDX-License-Identifier: Apache-2.0

// Package evaluators puts together the adapters of domain.Evaluators.
package evaluators

import (
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/cel"
	"github.com/Work-Fort/Flow/internal/infra/cron"
)

// New returns the evaluators Flow runs with.
func New() domain.Evaluators {
	return domain.Evaluators{Expressions: cel.Engine{}, Cron: cron.Parser{}}
}
