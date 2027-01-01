// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/workflow"
)

type stubWaker struct{}

func (stubWaker) WakeAgent(context.Context, domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil
}

func TestNewWakeController(t *testing.T) {
	chat := sharkfininfra.New("http://sharkfin.invalid", "k")
	cases := []struct {
		name string
		cfg  ServerConfig
		chat Sharkfin
		want bool
	}{
		{"no sharkfin", ServerConfig{AgentWaker: stubWaker{}}, nil, false},
		{"no waker", ServerConfig{}, chat, false},
		{"configured waker", ServerConfig{AgentWaker: stubWaker{}}, chat, true},
	}
	for _, tc := range cases {
		ctrl, err := newWakeController(tc.cfg, nil, tc.chat)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if (ctrl != nil) != tc.want {
			t.Errorf("%s: controller = %v, want %v", tc.name, ctrl != nil, tc.want)
		}
	}
}

type freshDirectory struct {
	domain.PrincipalDirectory
	list []domain.Principal
	err  error
}

func (d freshDirectory) FreshPrincipals(context.Context) ([]domain.Principal, error) {
	return d.list, d.err
}

type wakeSpecs struct {
	ids []string
	err error
}

func (s wakeSpecs) GetAgentWakeSpec(_ context.Context, id string) (*domain.AgentWakeSpec, error) {
	if s.err != nil || !slices.Contains(s.ids, id) {
		return nil, s.err
	}
	return &domain.AgentWakeSpec{}, nil
}

// hiveAgents is Hive's wake specs and the agents that have a VM.
type hiveAgents struct {
	wakeSpecs
	vms   []string
	vmErr error
}

func (h hiveAgents) HasAgentVM(_ context.Context, id string) (bool, error) {
	return h.vmErr == nil && slices.Contains(h.vms, id), h.vmErr
}

func TestPersistentAgents(t *testing.T) {
	agent := func(id, name string) domain.Principal {
		return domain.Principal{Kind: "agent", Principal: id, Username: name, Enabled: true}
	}
	disabled, person, unnamed := agent("agt-2", "Lead"), agent("agt-2", "lead"), agent("", "lead")
	disabled.Enabled = false
	person.Kind = "user"
	lead := agent("agt-1", "lead")
	down := errors.New("down")
	all := []string{"agt-1", "agt-2", "lead", ""}
	specs, vms := wakeSpecs{ids: all}, hiveAgents{vms: all}
	for name, tc := range map[string]struct {
		dir   domain.PrincipalDirectory
		specs domain.AgentWakeSpecSource
		want  string
		err   bool
	}{
		"found":                      {freshDirectory{list: []domain.Principal{agent("agt-9", "other"), lead}}, specs, "agt-1", false},
		"same ID and name":           {freshDirectory{list: []domain.Principal{agent("lead", "lead")}}, specs, "lead", false},
		"renamed away":               {freshDirectory{list: []domain.Principal{agent("agt-1", "boss")}}, specs, "", false},
		"the ID is not the username": {freshDirectory{list: []domain.Principal{agent("lead", "boss")}}, specs, "", false},
		"other case":                 {freshDirectory{list: []domain.Principal{agent("agt-1", "Lead")}}, specs, "", false},
		"also a disabled agent":      {freshDirectory{list: []domain.Principal{lead, disabled}}, specs, "", false},
		"also a person":              {freshDirectory{list: []domain.Principal{lead, person}}, specs, "", false},
		"also another's ID":          {freshDirectory{list: []domain.Principal{lead, agent("LEAD", "x")}}, specs, "", false},
		"also one without an ID":     {freshDirectory{list: []domain.Principal{lead, unnamed}}, specs, "", false},
		"only one without an ID":     {freshDirectory{list: []domain.Principal{unnamed}}, specs, "", false},
		"a person":                   {freshDirectory{list: []domain.Principal{person}}, specs, "", false},
		"disabled":                   {freshDirectory{list: []domain.Principal{{Kind: "agent", Principal: "agt-1", Username: "lead"}}}, specs, "", false},
		"no wake spec":               {freshDirectory{list: []domain.Principal{lead}}, wakeSpecs{}, "", false},
		"only a VM":                  {freshDirectory{list: []domain.Principal{lead}}, vms, "agt-1", false},
		"neither spec nor VM":        {freshDirectory{list: []domain.Principal{lead}}, hiveAgents{vms: []string{"lead"}}, "", false},
		"VM unknown":                 {freshDirectory{list: []domain.Principal{lead}}, hiveAgents{vmErr: down}, "", true},
		"spec, VM unknown":           {freshDirectory{list: []domain.Principal{lead}}, hiveAgents{wakeSpecs: specs, vmErr: down}, "agt-1", false},
		"VM, wake spec unknown":      {freshDirectory{list: []domain.Principal{lead}}, hiveAgents{wakeSpecs: wakeSpecs{err: down}, vms: all}, "", true},
		"VM, disabled":               {freshDirectory{list: []domain.Principal{{Kind: "agent", Principal: "agt-1", Username: "lead"}}}, vms, "", false},
		"VM, ambiguous":              {freshDirectory{list: []domain.Principal{lead, disabled}}, vms, "", false},
		"VM, a person":               {freshDirectory{list: []domain.Principal{person}}, vms, "", false},
		"VM, without an ID":          {freshDirectory{list: []domain.Principal{unnamed}}, vms, "", false},
		"wake spec unknown":          {freshDirectory{list: []domain.Principal{lead}}, wakeSpecs{err: down}, "", true},
		"directory down":             {freshDirectory{list: []domain.Principal{lead}, err: down}, specs, "", true},
		"no source of wake specs":    {freshDirectory{list: []domain.Principal{lead}}, nil, "", true},
		"no directory":               {nil, specs, "", true},
		"only a cached directory":    {&fakeDirectory{}, specs, "", true},
	} {
		// The local runtime changes nothing about it: Hive decides if there is one.
		for _, local := range []bool{false, true} {
			p := newPersistentAgents(ServerConfig{Hive: Hive{Principals: tc.dir}, AgentWakeSpecs: tc.specs, LocalAgentWake: local}, nil)
			if got, err := p.find(t.Context(), "lead"); got != tc.want || (err != nil) != tc.err {
				t.Errorf("%s (local %v): %q, %v", name, local, got, err)
			}
		}
	}

	// Containers decide alone only in local mode, and only if there surely is no Hive.
	for name, tc := range map[string]struct {
		cfg  ServerConfig
		want bool
	}{
		"local without Hive": {ServerConfig{LocalAgentWake: true}, true},
		"Pylon named none":   {ServerConfig{LocalAgentWake: true, Hive: Hive{Missing: true}}, false},
		"cluster":            {ServerConfig{}, false},
	} {
		if got := newPersistentAgents(tc.cfg, &workflow.Service{}).noHive; got != tc.want {
			t.Errorf("%s: containers decide = %v", name, got)
		}
	}
	for _, exists := range []bool{true, false} {
		p := persistentAgents{noHive: true, hasContainer: func(context.Context, string) (bool, error) { return exists, nil }}
		if got, err := p.find(t.Context(), "lead"); err != nil || (got == "lead") != exists {
			t.Errorf("container %v: %q, %v", exists, got, err)
		}
	}
	p := persistentAgents{noHive: true, hasContainer: func(context.Context, string) (bool, error) { return false, down }}
	if got, err := p.find(t.Context(), "lead"); got != "" || err == nil {
		t.Errorf("container engine down: %q, %v", got, err)
	}

	// With Hive, a container counts in local mode if Hive has neither spec nor VM.
	cfg := ServerConfig{Hive: Hive{Principals: freshDirectory{list: []domain.Principal{lead}}}, AgentWakeSpecs: hiveAgents{}}
	if newPersistentAgents(cfg, &workflow.Service{}).hasContainer != nil {
		t.Error("containers count in cluster mode")
	}
	cfg.LocalAgentWake = true
	for name, tc := range map[string]struct {
		hive   hiveAgents
		exists bool
		engine error
		want   string
		err    bool
	}{
		"container":              {hiveAgents{}, true, nil, "agt-1", false},
		"no container":           {hiveAgents{}, false, nil, "", false},
		"engine down":            {hiveAgents{}, false, down, "", true},
		"container, VM unknown":  {hiveAgents{vmErr: down}, true, nil, "", true},
		"wake spec, engine down": {hiveAgents{wakeSpecs: specs}, false, down, "agt-1", false},
	} {
		cfg.AgentWakeSpecs = tc.hive
		p := newPersistentAgents(cfg, &workflow.Service{})
		if p.hasContainer == nil || p.noHive {
			t.Fatalf("%s: containers must count, but not alone", name)
		}
		p.hasContainer = func(_ context.Context, id string) (bool, error) { return tc.exists && id == "agt-1", tc.engine }
		if got, err := p.find(t.Context(), "lead"); got != tc.want || (err != nil) != tc.err {
			t.Errorf("local with Hive, %s: %q, %v", name, got, err)
		}
	}
}
