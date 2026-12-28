// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/webhook"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// scheduleKeys are the flags of the heartbeat scheduler and wake streams.
var scheduleKeys = []string{
	"schedule-tick-interval", "wake-ttl", "wake-keepalive", "schedule-webhook-secret-file",
}

func addScheduleFlags(flags *pflag.FlagSet) {
	flags.Duration("schedule-tick-interval", schedules.DefaultTickInterval, "How often due schedules fire (negative disables the scheduler)")
	flags.Duration("wake-ttl", domain.DefaultWakeTTL, "How long an agent wake waits to be acknowledged before it expires")
	flags.Duration("wake-keepalive", flowDaemon.DefaultWakeKeepAlive, "How often an idle wake stream sends a keepalive comment")
	flags.String("schedule-webhook-secret-file", "", "Path to the whsec_ secret that signs the schedule.fired webhooks of schedules with an http(s) target (or set FLOW_SCHEDULE_WEBHOOK_SECRET; unset refuses such targets)")
}

// injectSchedules configures the scheduler. The webhook secret comes from
// --schedule-webhook-secret-file or FLOW_SCHEDULE_WEBHOOK_SECRET and is
// never logged.
func injectSchedules(cfg *flowDaemon.ServerConfig) error {
	cfg.ScheduleTickInterval = viper.GetDuration("schedule-tick-interval")
	cfg.WakeTTL = viper.GetDuration("wake-ttl")
	cfg.WakeKeepAlive = viper.GetDuration("wake-keepalive")
	secret, err := readSecret(viper.GetString("schedule-webhook-secret-file"), viper.GetString("schedule-webhook-secret"), "--schedule-webhook-secret-file")
	if err != nil {
		return err
	}
	if secret == "" {
		return nil
	}
	signer, err := stdwebhook.NewVerifier(secret)
	if err != nil {
		return fmt.Errorf("schedule webhook secret: %w", err)
	}
	cfg.ScheduleWebhooks = webhook.New(signer)
	return nil
}
