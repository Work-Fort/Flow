// SPDX-License-Identifier: Apache-2.0

// Package peers connects Flow to the services it works with: it sets the ports of
// the server's configuration to the adapters of internal/infra. The daemon and
// pkg/embed share it.
package peers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pylonclient "github.com/Work-Fort/Pylon/client/go"
	"github.com/charmbracelet/log"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/infra/catalog"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/provisioncaller"
	pyloninfra "github.com/Work-Fort/Flow/internal/infra/pylon"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// Config is how Flow reaches the services it works with. Hive and Sharkfin are
// asked for at Pylon unless they are addressed directly (BaseURL is set).
type Config struct {
	ServiceToken string

	PylonURL string
	// Pylon has the credentials for reading the ceremony origins at PylonURL.
	Pylon svcclient.Config
	// PylonHive and PylonSharkfin are the names of the services in Pylon.
	PylonHive, PylonSharkfin string

	Hive     svcclient.Config
	Sharkfin sharkfininfra.Config
	Combine  svcclient.Config

	// WakeViaPylon makes the Hive that Pylon finds the waker of agents.
	WakeViaPylon bool

	// Transport, when set, sends the requests to all of these services.
	Transport http.RoundTripper
}

// Connect sets the ports of cfg that the services implement. Only a broken
// configuration of a directly addressed Hive is an error; otherwise a service
// that can't be reached turns off what needs it.
func (p Config) Connect(cfg *flowDaemon.ServerConfig) error {
	if p.Transport != nil {
		p.Pylon.Transport, p.Hive.Transport, p.Combine.Transport, p.Sharkfin.Transport = p.Transport, p.Transport, p.Transport, p.Transport
	}
	hive := p.Hive
	if hive.BaseURL != "" {
		adapter, err := hiveinfra.NewWithConfig(hive)
		if err != nil {
			return fmt.Errorf("init hive identity: %w", err)
		}
		setHive(cfg, adapter)
		dir, err := hiveinfra.NewDirectory(hive)
		if err != nil {
			return fmt.Errorf("init hive principal directory: %w", err)
		}
		cfg.Hive.Principals = dir
		log.Info("hive identity enabled", "mtls", hive.ClientCert != "",
			"token", hive.ClientCert == "" && hive.TokenFile == "" && strings.TrimSpace(hive.Token) != "",
			"token_file", hive.ClientCert == "" && hive.TokenFile != "")
	}
	if p.Sharkfin.BaseURL != "" {
		cfg.Sharkfin = sharkfininfra.NewWithConfig(p.Sharkfin)
		log.Info("sharkfin chat enabled", "mtls", p.Sharkfin.ClientCertFile != "", "api_key", p.Sharkfin.APIKey != "")
	}
	if p.PylonURL != "" {
		if found := p.discover(cfg); found.BaseURL != "" {
			hive = found
		}
		p.setPylonReaders(cfg)
	}
	if hive.BaseURL != "" {
		setHiveReaders(cfg, hive)
	}
	cfg.Provisioning = provisioncaller.New(map[string]svcclient.Config{
		provisioning.ServiceHive:    hive,
		provisioning.ServiceCombine: p.Combine,
		provisioning.ServiceSharkfin: {
			BaseURL: p.Sharkfin.BaseURL, Token: p.Sharkfin.APIKey,
			ClientCert: p.Sharkfin.ClientCertFile, ClientKey: p.Sharkfin.ClientKeyFile, CACert: p.Sharkfin.CACertFile,
			Transport: p.Transport,
		},
	})
	return nil
}

// discover asks Pylon, once, for the services that aren't addressed directly.
// It returns how to reach the Hive it found.
func (p Config) discover(cfg *flowDaemon.ServerConfig) (hive svcclient.Config) {
	if p.Hive.BaseURL != "" && p.Sharkfin.BaseURL != "" {
		return hive
	}
	find := p.finder()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if p.Hive.BaseURL == "" {
		if found, err := find(ctx, p.PylonHive); err != nil {
			log.Warn("hive not found in Pylon, identity checks disabled", "err", err)
			cfg.Hive.Missing = true
		} else {
			hive = svcclient.Config{Name: "hive", BaseURL: found, Token: p.ServiceToken, Transport: p.Transport}
			if p.Transport == nil {
				setHive(cfg, hiveinfra.New(hive.BaseURL, hive.Token))
			} else if adapter, err := hiveinfra.NewWithConfig(hive); err == nil {
				setHive(cfg, adapter)
			}
			if dir, err := hiveinfra.NewDirectory(hive); err == nil {
				cfg.Hive.Principals = dir
			}
			p.setWaker(cfg, hive)
		}
	}
	if p.Sharkfin.BaseURL == "" {
		if found, err := find(ctx, p.PylonSharkfin); err != nil {
			log.Warn("sharkfin not found in Pylon, chat disabled", "err", err)
			reportNoSharkfin(cfg.Health, err)
		} else {
			cfg.Sharkfin = sharkfininfra.NewWithConfig(sharkfininfra.Config{BaseURL: found, APIKey: p.ServiceToken, Transport: p.Transport})
		}
	}
	return hive
}

// finder returns the lookup of a service's address in Pylon.
func (p Config) finder() func(ctx context.Context, name string) (baseURL string, err error) {
	if p.Transport == nil {
		pylon := pylonclient.New(p.PylonURL, p.ServiceToken)
		return func(ctx context.Context, name string) (string, error) {
			found, err := pylon.ServiceByName(ctx, name)
			if err != nil {
				return "", err
			}
			return found.BaseURL, nil
		}
	}
	pylon, err := pyloninfra.NewOrigins(svcclient.Config{BaseURL: p.PylonURL, Token: p.ServiceToken, Transport: p.Transport})
	if err != nil {
		return func(context.Context, string) (string, error) { return "", err }
	}
	return pylon.ServiceURL
}

func setHive(cfg *flowDaemon.ServerConfig, a *hiveinfra.Adapter) {
	cfg.Hive.Identity, cfg.Hive.Agents, cfg.Hive.Switches = a, a, a
}

// setWaker lets the Hive that Pylon found wake agents, or tell how the local
// runtime starts them, when the flags name no other. Either way it tells which
// agents have a wake spec or a VM.
func (p Config) setWaker(cfg *flowDaemon.ServerConfig, hive svcclient.Config) {
	if cfg.AgentWaker != nil || hive.BaseURL == "" {
		return
	}
	if (cfg.LocalAgentWake || p.WakeViaPylon) && cfg.AgentWakeSpecs == nil {
		if c, err := hiveinfra.NewWakeSpecClient(hive); err == nil {
			cfg.AgentWakeSpecs = c
		}
	}
	if p.WakeViaPylon {
		if c, err := hiveinfra.NewWakeClient(hive); err != nil {
			log.Warn("agents are not woken", "err", fmt.Errorf("hive wake client: %w", err))
		} else {
			cfg.AgentWaker = c
		}
	}
}

// setHiveReaders sets what Flow only reads from Hive. Without one of them, just
// its feature is off.
func setHiveReaders(cfg *flowDaemon.ServerConfig, hive svcclient.Config) {
	if cfg.ModelIssues == nil {
		if c, err := hiveinfra.NewModelIssueClient(hive); err != nil {
			log.Warn("hive model issues disabled", "err", err)
		} else {
			cfg.ModelIssues = c
		}
	}
	if c, err := hiveinfra.NewTeamClient(hive); err != nil {
		log.Warn("hive team directory disabled", "err", err)
	} else {
		cfg.Hive.Teams = c
	}
	if c, err := hiveinfra.NewFleetPauseClient(hive); err != nil {
		log.Warn("pauses in Hive are not followed", "err", err)
	} else {
		cfg.Hive.Pauses = c
	}
	if c, err := hiveinfra.NewMemoryClient(hive); err != nil {
		log.Warn("hive agent memory disabled", "err", err)
	} else {
		cfg.Hive.Memory = c
	}
}

// setPylonReaders sets what Flow asks Pylon for on every use: the origins of ceremonies
// and the approved catalogs.
func (p Config) setPylonReaders(cfg *flowDaemon.ServerConfig) {
	pc := p.Pylon
	if pc.BaseURL = p.PylonURL; pc.ClientCert == "" && pc.Token == "" {
		pc.Token = p.ServiceToken
	}
	origins, err := pyloninfra.NewOrigins(pc)
	if err != nil {
		log.Error("hardware-key ceremonies and imports of workflows are off: Pylon can't be addressed", "err", err)
		return
	}
	cfg.CeremonyOrigins, cfg.CatalogSources, cfg.WorkflowCatalog = origins, origins, catalog.New()
}

// reportNoSharkfin shows in the health why chat is off. Flow asks Pylon only
// once. A Pylon that has no Sharkfin is a valid setup, one that fails is not.
func reportNoSharkfin(health *flowDaemon.HealthService, err error) {
	if health == nil {
		return
	}
	res := flowDaemon.CheckResult{Severity: flowDaemon.SeverityOK, Message: "not registered in Pylon when Flow started; chat is off"}
	if !errors.Is(err, pylonclient.ErrNotFound) {
		res = flowDaemon.CheckResult{Severity: flowDaemon.SeverityWarning, Message: "Pylon did not answer when Flow started; chat is off until Flow restarts"}
	}
	health.RegisterBootCheck("sharkfin", func(context.Context) flowDaemon.CheckResult { return res })
}
