// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// How a worker finds its network settings. The environment only holds the
// paths, because a proxy URL may contain a password.
const (
	proxyFileVar  = "ADJUTANT_PROXY_FILE"
	proxyFilePath = domain.WorkerSecretsDir + "/network/proxy.env"
	extraCAVar    = "ADJUTANT_EXTRA_CA_FILE"
	extraCAPath   = domain.WorkerSecretsDir + "/network/extra-ca.pem"
)

// workerServiceVars hold the URLs of the services that workers reach directly.
var workerServiceVars = []string{"FLOW_URL", "SHARKFIN_URL", "SHARKFIN_DAEMON", "HIVE_URL", "COMBINE_URL"}

const networkSettings = "network settings"

// GetAgentNetwork returns the network settings, including proxy passwords.
func (s *Service) GetAgentNetwork(ctx context.Context) (domain.AgentNetwork, error) {
	if err := s.requireLocalMode(networkSettings); err != nil {
		return domain.AgentNetwork{}, err
	}
	return s.store.GetAgentNetwork(ctx)
}

// SetAgentNetwork replaces all network settings and returns the result. Running
// workers keep what they have.
func (s *Service) SetAgentNetwork(ctx context.Context, n domain.AgentNetwork, actor string) (domain.AgentNetwork, error) {
	if err := s.requireLocalMode(networkSettings); err != nil {
		return domain.AgentNetwork{}, err
	}
	if err := n.Clean(); err != nil {
		return domain.AgentNetwork{}, err
	}
	old, err := s.store.PutAgentNetwork(ctx, n)
	if err != nil {
		return domain.AgentNetwork{}, err
	}
	// The app also sends unchanged settings, at every start.
	if changed := n.ChangedFields(old); len(changed) > 0 {
		s.recordAudit(context.WithoutCancel(ctx), nil, domain.AuditEvent{Type: domain.AuditEventAgentNetworkUpdated, AgentID: actor,
			Payload: mustMarshalJSON(map[string]any{"fields": changed, "actor": actor})})
	}
	return n, nil
}

// withNetwork adds the current network settings to a local worker's spec. It
// must come last, because it reads the final service URLs.
func (s *Service) withNetwork(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	n, err := s.store.GetAgentNetwork(ctx)
	if err != nil {
		return spec, err
	}
	return deliverNetwork(spec, n), nil
}

// deliverNetwork is withNetwork with the settings n.
func deliverNetwork(spec domain.WorkerSpec, n domain.AgentNetwork) domain.WorkerSpec {
	spec.Env, spec.Secrets = maps.Clone(spec.Env), slices.Clone(spec.Secrets)
	deliver := func(name, path, data string) {
		// A worker does not start when one of these names a missing file.
		delete(spec.Env, name)
		if data != "" {
			spec.Env[name] = path
			spec.Secrets = append(spec.Secrets, domain.WorkerSecret{Path: path, Data: domain.Secret(data)})
		}
	}
	deliver(proxyFileVar, proxyFilePath, proxyFile(n, spec.Env))
	deliver(extraCAVar, extraCAPath, n.CABundle)
	return spec
}

// proxyFile returns the content of a worker's proxy file, or "" without a proxy.
func proxyFile(n domain.AgentNetwork, env map[string]string) string {
	var b strings.Builder
	if n.HTTPProxy != "" {
		fmt.Fprintf(&b, "HTTP_PROXY=%s\n", n.HTTPProxy.Reveal())
	}
	if n.HTTPSProxy != "" {
		fmt.Fprintf(&b, "HTTPS_PROXY=%s\n", n.HTTPSProxy.Reveal())
	}
	if b.Len() == 0 {
		return ""
	}
	urls := make([]string, 0, len(workerServiceVars))
	for _, name := range workerServiceVars {
		urls = append(urls, env[name])
	}
	fmt.Fprintf(&b, "NO_PROXY=%s\n", n.NoProxyList(urls...))
	return b.String()
}
