// SPDX-License-Identifier: Apache-2.0
package config

import "github.com/Work-Fort/Flow/internal/infra/evaluators"

// ruleEvaluators checks the filters and cron expressions of rules. The package
// wires the adapters itself, as cmd/ does for the daemon: programs outside this
// module call Load and Parse, and can't import internal/infra to pass them in.
var ruleEvaluators = evaluators.New()
