// SPDX-License-Identifier: Apache-2.0

// Package cron implements domain.CronParser with robfig/cron.
package cron

import (
	"github.com/robfig/cron/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Parser parses 5-field cron expressions.
type Parser struct{}

var _ domain.CronParser = Parser{}

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ParseCron implements domain.CronParser.
func (Parser) ParseCron(expr string) (domain.CronSchedule, error) {
	sch, err := parser.Parse(expr)
	if err != nil {
		return nil, err
	}
	return sch, nil
}
