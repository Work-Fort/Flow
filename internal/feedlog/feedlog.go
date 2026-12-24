// SPDX-License-Identifier: Apache-2.0

// Package feedlog logs events from other services that Flow could not read.
package feedlog

import (
	"regexp"

	"github.com/charmbracelet/log"
)

// Feeds Flow reads from other services.
const (
	SharkfinWebhook      = "sharkfin_webhook"
	CombineWebhook       = "combine_webhook"
	CombineUpstreamEvent = "combine_upstream_events"
	NexusJobWebhook      = "nexus_job_webhook"
	NexusVMEvents        = "nexus_vm_events"
	HiveAutoSwitchAgents = "hive_auto_switch_agents"
)

// Unparsed logs an event of feed that could not be read: the feed, the event
// type (empty when not known) and the error, never the event body.
func Unparsed(feed, eventType string, err error, keyvals ...any) {
	log.Warn("event from another service not readable",
		append([]any{"feed", feed, "event", eventType, "err", Redact(err)}, keyvals...)...)
}

// protojson quotes the value it could not read after these phrases.
var valueInError = regexp.MustCompile(`(invalid (?:[\w.]+ )?value(?: for [^:]*field [^:\s]+)?|unexpected token|invalid UTF-8|invalid character)[: ].*$`)

// Redact returns err's text without the values protojson quotes from the
// body, so a log line never carries message content.
func Redact(err error) string {
	if err == nil {
		return ""
	}
	return valueInError.ReplaceAllString(err.Error(), "$1")
}
