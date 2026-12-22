// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/webhookout"
)

const webhookSubscribersKey = "webhook-subscribers"

// webhookKeys are the flags of outgoing webhooks.
var webhookKeys = []string{"webhook-subscribers-file", "webhook-retry-base", "webhook-retry-max", "webhook-max-age", "webhook-retention"}

func addWebhookFlags(flags *pflag.FlagSet) {
	flags.String("webhook-subscribers-file", "", "YAML or JSON file listing the services Flow sends Standard Webhooks to (id, url, secret_file, events, principal); replaces webhook-subscribers in the config file")
	flags.Duration("webhook-retry-base", webhookout.DefaultRetryBase, "First wait before an outgoing webhook is sent again; it doubles after each failure")
	flags.Duration("webhook-retry-max", webhookout.DefaultRetryMax, "Longest wait between attempts of an outgoing webhook")
	flags.Duration("webhook-max-age", webhookout.DefaultMaxAge, "How long Flow keeps trying an outgoing webhook before it gives up and audits it")
	flags.Duration("webhook-retention", webhookout.DefaultRetention, "How long delivered and given-up outgoing webhooks stay in the outbox before they are deleted (pending ones are never deleted)")
}

// webhookSubscriberConfig is one entry of webhook-subscribers.
type webhookSubscriberConfig struct {
	ID         string   `yaml:"id" mapstructure:"id"`
	URL        string   `yaml:"url" mapstructure:"url"`
	SecretFile string   `yaml:"secret_file" mapstructure:"secret_file"`
	Events     []string `yaml:"events" mapstructure:"events"`
	Principal  string   `yaml:"principal" mapstructure:"principal"`
}

// readWebhookSubscribers reads --webhook-subscribers-file or, without it,
// webhook-subscribers in the config file.
func readWebhookSubscribers() ([]webhookSubscriberConfig, error) {
	var list []webhookSubscriberConfig
	if f := strings.TrimSpace(viper.GetString("webhook-subscribers-file")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read --webhook-subscribers-file: %w", err)
		}
		if err := yaml.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("--webhook-subscribers-file: %w", err)
		}
		return list, nil
	}
	if viper.Get(webhookSubscribersKey) == nil {
		return nil, nil
	}
	if err := viper.UnmarshalKey(webhookSubscribersKey, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", webhookSubscribersKey, err)
	}
	return list, nil
}

// webhookSubscribers checks the configured subscribers and reads their
// secrets.
func webhookSubscribers() ([]domain.WebhookSubscriber, error) {
	list, err := readWebhookSubscribers()
	if err != nil {
		return nil, err
	}
	out := make([]domain.WebhookSubscriber, 0, len(list))
	for i, c := range list {
		name := c.ID
		if name == "" {
			name = fmt.Sprintf("#%d", i+1)
		}
		switch {
		case strings.TrimSpace(c.ID) == "":
			return nil, fmt.Errorf("webhook subscriber %s: id is required", name)
		case !strings.HasPrefix(c.URL, "http://") && !strings.HasPrefix(c.URL, "https://"):
			return nil, fmt.Errorf("webhook subscriber %s: url must be http(s)", name)
		case strings.TrimSpace(c.SecretFile) == "":
			return nil, fmt.Errorf("webhook subscriber %s: secret_file is required", name)
		case len(c.Events) == 0:
			return nil, fmt.Errorf("webhook subscriber %s: events is required (for example hold.*)", name)
		case strings.TrimSpace(c.Principal) == "":
			return nil, fmt.Errorf("webhook subscriber %s: principal is required", name)
		}
		b, err := os.ReadFile(c.SecretFile)
		if err != nil {
			return nil, fmt.Errorf("webhook subscriber %s: read secret_file: %w", name, err)
		}
		secret := strings.TrimSpace(string(b))
		if secret == "" {
			return nil, errors.New("webhook subscriber " + name + ": secret_file is empty")
		}
		out = append(out, domain.WebhookSubscriber{
			ID: strings.TrimSpace(c.ID), URL: c.URL, Secret: secret, Events: c.Events, Principal: strings.TrimSpace(c.Principal),
		})
	}
	return out, nil
}

// injectWebhooks sets up the outgoing webhook sender when subscribers are
// configured. store is the database (the outbox), audit the audit sink.
func injectWebhooks(cfg *flowDaemon.ServerConfig, store domain.Store, audit domain.AuditEventStore) error {
	subs, err := webhookSubscribers()
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}
	outbox, ok := store.(domain.WebhookOutboxStore)
	if !ok {
		return errors.New("webhook subscribers need a store with an outbox")
	}
	sender, err := webhookout.New(webhookout.Config{
		Store: outbox, Audit: audit, Subscribers: subs,
		RetryBase: viper.GetDuration("webhook-retry-base"),
		RetryMax:  viper.GetDuration("webhook-retry-max"),
		MaxAge:    viper.GetDuration("webhook-max-age"),
		Retention: viper.GetDuration("webhook-retention"),
	})
	if err != nil {
		return err
	}
	cfg.HoldWebhooks = sender
	return nil
}
