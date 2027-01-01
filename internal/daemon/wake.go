// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/pendingwakes"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// newPendingWakes builds the queue of refused wakes around cfg.AgentWaker, or
// returns nil when nothing wakes agents or Flow runs no background work.
func newPendingWakes(cfg ServerConfig, svc *workflow.Service, chat Sharkfin) (*pendingwakes.Queue, error) {
	if cfg.AgentWaker == nil || cfg.BackgroundCtx == nil || cfg.Store == nil {
		return nil, nil
	}
	pc := pendingwakes.Config{
		Store: cfg.Store, Waker: cfg.AgentWaker, DefaultChannel: cfg.DefaultNotifyChannel,
		Paused: true,
		MaxAge: cfg.WakeMaxAge, MaxHold: cfg.WakeMaxHold, Loops: cfg.Loops, OnRelease: svc.RetryWorkerStarts,
	}
	if chat != nil {
		pc.Chat = chat
	}
	return pendingwakes.New(pc)
}

// pendingWakeCount counts the refused wakes that are tried again; nil without
// a store.
func pendingWakeCount(store domain.Store) func(context.Context) (int, error) {
	if store == nil {
		return nil
	}
	return func(ctx context.Context) (int, error) {
		list, err := store.ListPendingWakes(ctx)
		return len(list), err
	}
}

// newWakeController builds the part of the Wake Controller that follows
// Sharkfin's wake events, or returns nil when Sharkfin or cfg.AgentWaker is
// missing. It doesn't run yet.
func newWakeController(cfg ServerConfig, svc *workflow.Service, chat Sharkfin) (*wakecontroller.Controller, error) {
	if chat == nil || cfg.AgentWaker == nil {
		return nil, nil
	}
	waker := cfg.AgentWaker
	ctrl, err := wakecontroller.New(wakecontroller.Config{
		Stream:   chat,
		Waker:    waker,
		Chat:     chat,
		Cooldown: cfg.WakeCooldown,
		// A channel message starts persistent agents only.
		RunsWorkers:     svc.RunsWorkers,
		PersistentAgent: newPersistentAgents(cfg, svc).find,
	})
	if err != nil {
		return nil, err
	}
	log.Info("wake controller configured", "waker", fmt.Sprintf("%T", waker), "cooldown", cfg.WakeCooldown)
	return ctrl, nil
}

// persistentAgents tells which names belong to persistent agents. With Hive,
// that takes Hive's directory and something to wake the agent with: a wake
// spec, an existing VM or, in local mode, an existing container.
type persistentAgents struct {
	dir   domain.FreshPrincipalDirectory
	specs domain.AgentWakeSpecSource
	// vms is nil if the source of the wake specs doesn't know VMs.
	vms domain.AgentVMSource
	// hasContainer is for local mode; nil otherwise.
	hasContainer func(ctx context.Context, agentID string) (bool, error)
	// noHive lets hasContainer decide alone: local mode without any Hive.
	noHive bool
}

func newPersistentAgents(cfg ServerConfig, svc *workflow.Service) persistentAgents {
	p := persistentAgents{specs: cfg.AgentWakeSpecs}
	p.dir, _ = cfg.Hive.Principals.(domain.FreshPrincipalDirectory)
	p.vms, _ = cfg.AgentWakeSpecs.(domain.AgentVMSource)
	if cfg.LocalAgentWake && svc != nil {
		p.hasContainer = svc.HasAgentContainer
		p.noHive = cfg.Hive == (Hive{}) && cfg.AgentWakeSpecs == nil
	}
	return p
}

// find returns the canonical ID of the persistent agent whose username is
// exactly target, or "" when target isn't the name of exactly one entry, or
// that is not an active agent that can be woken.
func (p persistentAgents) find(ctx context.Context, target string) (string, error) {
	if p.noHive {
		if ok, err := p.hasContainer(ctx, target); err != nil || !ok {
			return "", err
		}
		return target, nil
	}
	if p.dir == nil || p.specs == nil {
		return "", errors.New("no principal directory or wake specs from Hive")
	}
	list, err := p.dir.FreshPrincipals(ctx)
	if err != nil {
		return "", err
	}
	var found []domain.Principal
	for _, e := range list {
		if strings.EqualFold(e.Principal, target) || strings.EqualFold(e.Username, target) {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		return "", nil
	}
	a := found[0]
	if a.Username != target || strings.TrimSpace(a.Principal) == "" || a.Kind != "agent" || !a.Enabled {
		return "", nil
	}
	if ok, err := p.wakeable(ctx, a.Principal); err != nil || !ok {
		return "", err
	}
	return a.Principal, nil
}

// wakeable reports whether there is something to wake the agent with. Many
// agents have a VM but no wake spec: Hive starts that VM and never recreates it.
func (p persistentAgents) wakeable(ctx context.Context, agentID string) (bool, error) {
	if spec, err := p.specs.GetAgentWakeSpec(ctx, agentID); err != nil || spec != nil {
		return err == nil, err
	}
	if p.vms != nil {
		if ok, err := p.vms.HasAgentVM(ctx, agentID); err != nil || ok {
			return err == nil, err
		}
	}
	if p.hasContainer != nil {
		return p.hasContainer(ctx, agentID)
	}
	return false, nil
}
