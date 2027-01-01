// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HiveAgent is the canonical JSON shape Flow's Hive adapter decodes.
// Field names mirror hive/lead/client/types.go (capitalised, matching
// the real Hive server's quirky JSON tags).
type HiveAgent struct {
	ID        string    `json:"ID"`
	Name      string    `json:"Name"`
	TeamID    string    `json:"TeamID"`
	CreatedAt time.Time `json:"CreatedAt"`
	UpdatedAt time.Time `json:"UpdatedAt"`
	NexusVMID string    `json:"NexusVMID,omitempty"`
	// Switch is the agent's on/off state; nil leaves it out, as an old Hive.
	Switch *HiveAgentSwitch `json:"Switch,omitempty"`
}

// HiveAgentSwitch mirrors hive/lead/client/types.go AgentSwitch.
type HiveAgentSwitch struct {
	Enabled bool   `json:"enabled"`
	Step    string `json:"step"`
}

type HiveRoleAssignment struct {
	AgentID  string `json:"AgentID"`
	RoleID   string `json:"RoleID"`
	Priority int    `json:"Priority"`
}

type HiveAgentWithRoles struct {
	HiveAgent
	Roles []HiveRoleAssignment `json:"roles"`
}

type HiveRole struct {
	ID        string    `json:"ID"`
	Name      string    `json:"Name"`
	ParentID  string    `json:"ParentID"`
	CreatedAt time.Time `json:"CreatedAt"`
	UpdatedAt time.Time `json:"UpdatedAt"`
}

// PoolAgent is the wire-shape Hive's claim/release/renew endpoints
// emit and consume. Field tags match hive/lead/client/types.go.
type PoolAgent struct {
	ID                string    `json:"ID"`
	Name              string    `json:"Name"`
	TeamID            string    `json:"TeamID"`
	AssignedRole      string    `json:"AssignedRole,omitempty"`
	CurrentProject    string    `json:"CurrentProject,omitempty"`
	CurrentWorkflowID string    `json:"CurrentWorkflowID,omitempty"`
	LeaseExpiresAt    time.Time `json:"LeaseExpiresAt,omitempty"`
}

// poolState tracks per-agent claim state inside the FakeHive.
type poolState struct {
	role, project, workflowID string
	leaseExpiresAt            time.Time
}

// FakeHive holds the seeded agents and roles. Tests mutate the maps
// before starting the server. The fake serves wire-format JSON only;
// it does not run any business logic.
type FakeHive struct {
	mu           sync.RWMutex
	agents       map[string]HiveAgentWithRoles // by agent ID
	roles        map[string]HiveRole           // by role ID
	pool         map[string]*poolState
	poolMeta     []PoolAgent
	claimCalls   int
	releaseCalls int
	renewCalls   int
	// principals is the principal directory; nil answers 404 like an older
	// Hive.
	principals []HivePrincipal
	// teams is the team directory; nil answers 404.
	teams  []HiveTeam
	memory map[string]int // agent ID -> documents
	// modelIssues is the body of GET /v1/model-issues, and modelIssuesCode its
	// status; 0 answers 404 like an older Hive.
	modelIssues     any
	modelIssuesCode int
	// pause is the body of GET /v1/fleet/pause, nil for an older Hive, and
	// pauseChanged is closed at its next change.
	pause        map[string]any
	pauseRev     uint64
	pauseChanged chan struct{}
	// asleep holds the agents POST /v1/agents/{id}/wake can start; wakeCalls
	// counts the calls per agent, and wakeReasons has their reasons.
	asleep      map[string]bool
	wakeCalls   map[string]int
	wakeReasons map[string][]string
	// wakeRoom decides, per agent, whether a wake finds room.
	wakeRoom map[string]func() bool

	// teamsUnchanged counts the reads of the team directory that got a 304.
	teamsUnchanged int
	// teamDigests are the digests of the creation history, from sequence number 0.
	teamDigests  []string
	provisioning hiveProvisioning
}

// SetWakeRoom makes wakes of agent id answer capacity_exceeded, with a long
// retry_after, whenever room returns false. A true answer starts the agent.
func (h *FakeHive) SetWakeRoom(id string, room func() bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wakeRoom[id] = room
}

// AddSleepingAgent registers an agent that wake calls start.
func (h *FakeHive) AddSleepingAgent(id string) {
	h.AddAgent(HiveAgentWithRoles{HiveAgent: HiveAgent{ID: id, Name: id}})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asleep[id] = true
}

// AddSleepingVM registers an agent that wake calls start in its existing VM. It
// has no wake spec.
func (h *FakeHive) AddSleepingVM(id, vmID string) {
	h.AddSleepingAgent(id)
	h.AddAgent(HiveAgentWithRoles{HiveAgent: HiveAgent{ID: id, Name: id, NexusVMID: vmID}})
}

// WakeReasons returns the reasons of the calls that asked agent id to wake.
func (h *FakeHive) WakeReasons(id string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.wakeReasons[id])
}

// WakeCalls returns how often agent id was asked to wake.
func (h *FakeHive) WakeCalls(id string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.wakeCalls[id]
}

// SetModelIssues sets what GET /v1/model-issues answers: the status and, for
// 200, the issues (objects as Hive's contract has them).
func (h *FakeHive) SetModelIssues(code int, issues []map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.modelIssuesCode = code
	h.modelIssues = map[string]any{"issues": append([]map[string]any{}, issues...)}
}

// SetPause sets Hive's pauses, with the next revision: fort is the AgentPauseState of the
// Fort, and teams those of teams by their ID, as Hive's contract has them.
func (h *FakeHive) SetPause(fort map[string]any, teams map[string]map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pauseRev++
	rev := strconv.FormatUint(h.pauseRev, 10)
	h.pause = map[string]any{"revision": rev, "fort": pauseState(fort, rev)}
	list := []map[string]any{}
	for id, st := range teams {
		list = append(list, map[string]any{"target_id": id, "state": pauseState(st, rev)})
	}
	if len(list) > 0 {
		h.pause["teams"] = list
	}
	if h.pauseChanged != nil {
		close(h.pauseChanged)
	}
	h.pauseChanged = make(chan struct{})
}

func pauseState(st map[string]any, rev string) map[string]any {
	out := map[string]any{"revision": rev}
	for k, v := range st {
		out[k] = v
	}
	if out["mode"] == "AGENT_PAUSE_MODE_IMMEDIATE" {
		out["last_stop_revision"] = rev
	}
	return out
}

// The states of HivePrincipal.AgentAccessState.
const (
	AgentActive   = "AGENT_ACCESS_STATE_ACTIVE"
	AgentDisabled = "AGENT_ACCESS_STATE_DISABLED"
)

// HivePrincipal is an entry of GET /v1/directory/principals.
type HivePrincipal struct {
	Kind      string   `json:"kind"`
	Principal string   `json:"principal"`
	Username  string   `json:"username"`
	IsLead    bool     `json:"is_lead"`
	Teams     []string `json:"teams,omitempty"`   // slugs
	TeamID    string   `json:"team_id,omitempty"` // primary team of an agent
	// AgentAccessState is AgentActive, AgentDisabled or, as from an older Hive,
	// empty. People have none.
	AgentAccessState string `json:"agent_access_state,omitempty"`
}

// HiveTeam is an entry of GET /v1/directory/teams.
type HiveTeam struct {
	ID       string          `json:"id"`
	Slug     string          `json:"slug"`
	Members  []HivePrincipal `json:"members"`
	Projects []HiveProject   `json:"projects"`
	// Set by CreateTeam.
	CreatedSeq    uint64 `json:"created_seq,omitempty,string"`
	HistoryDigest string `json:"creation_history_digest,omitempty"`
}

// HiveProject is a project of a HiveTeam.
type HiveProject struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	LeadAgentIDs []string `json:"lead_agent_ids,omitempty"`
}

// SetTeams sets the team directory.
func (h *FakeHive) SetTeams(t ...HiveTeam) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.teams = t
}

// teamEpoch is the directory_epoch of the history that CreateTeam makes.
const teamEpoch = "7c1f0b6de2a94835b0c4d7e8f1a26394"

func teamHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// CreateTeam adds a team to the directory and to its creation history. Teams from
// SetTeams have no history, as with an older Hive.
func (h *FakeHive) CreateTeam(t HiveTeam) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.teamDigests == nil {
		h.teamDigests = []string{teamHash("workfort-hive-team-history-v1:" + teamEpoch + ":0")}
	}
	n := len(h.teamDigests)
	t.CreatedSeq, t.HistoryDigest = uint64(n), teamHash(fmt.Sprintf("%s:%d:%s", h.teamDigests[n-1], n, t.ID))
	h.teamDigests = append(h.teamDigests, t.HistoryDigest)
	h.teams = append(slices.Clone(h.teams), t)
}

// DeleteTeam removes a team from the directory. Its place in the history stays.
func (h *FakeHive) DeleteTeam(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.teams = slices.DeleteFunc(slices.Clone(h.teams), func(t HiveTeam) bool { return t.ID == id })
}

// SetPrincipals sets the principal directory.
func (h *FakeHive) SetPrincipals(p ...HivePrincipal) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.principals = p
}

// SetMemory sets how many memory documents an agent has. One that is not set
// has one document.
func (h *FakeHive) SetMemory(agentID string, documents int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memory == nil {
		h.memory = map[string]int{}
	}
	h.memory[agentID] = documents
}

// NewFakeHive returns an empty FakeHive. Use AddAgent / AddRole to seed.
func NewFakeHive() *FakeHive {
	return &FakeHive{
		agents: make(map[string]HiveAgentWithRoles),
		roles:  make(map[string]HiveRole),

		asleep:      make(map[string]bool),
		wakeCalls:   make(map[string]int),
		wakeReasons: make(map[string][]string),
		wakeRoom:    make(map[string]func() bool),
	}
}

func (h *FakeHive) AddAgent(a HiveAgentWithRoles) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agents[a.ID] = a
}

func (h *FakeHive) AddRole(r HiveRole) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.roles[r.ID] = r
}

// SeedPoolAgent registers a free agent the fake will hand out via
// /v1/agents/claim.
func (h *FakeHive) SeedPoolAgent(id, name, teamID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pool == nil {
		h.pool = make(map[string]*poolState)
	}
	h.pool[id] = nil // nil = unclaimed
	h.poolMeta = append(h.poolMeta, PoolAgent{ID: id, Name: name, TeamID: teamID})
}

// ClaimCalls / ReleaseCalls / RenewCalls return per-method call counts.
func (h *FakeHive) ClaimCalls() int   { h.mu.RLock(); defer h.mu.RUnlock(); return h.claimCalls }
func (h *FakeHive) ReleaseCalls() int { h.mu.RLock(); defer h.mu.RUnlock(); return h.releaseCalls }
func (h *FakeHive) RenewCalls() int   { h.mu.RLock(); defer h.mu.RUnlock(); return h.renewCalls }

// Start begins serving on a random port. Returns the base URL and a
// stop function.
func (h *FakeHive) Start() (baseURL string, stop func()) {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v1/directory/principals", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		list := h.principals
		h.mu.RUnlock()
		if list == nil {
			writeHiveError(w, http.StatusNotFound, "not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"principals": list})
	})

	mux.HandleFunc("POST /v1/agents/{id}/wake", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.mu.Lock()
		h.wakeCalls[id]++
		h.wakeReasons[id] = append(h.wakeReasons[id], body.Reason)
		asleep, room := h.asleep[id], h.wakeRoom[id]
		h.mu.Unlock()
		if !asleep {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "not_wakeable", "agent_id": id, "error": "no persistent VM"})
			return
		}
		if room != nil && !room() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "capacity_exceeded", "agent_id": id, "retry_after_seconds": 300, "error": "no room"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "waking", "agent_id": id})
	})

	// Only agents that can be woken have a wake spec, except those with a VM.
	mux.HandleFunc("GET /v1/agents/{id}/wake-spec", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		id := r.PathValue("id")
		hasSpec := h.asleep[id] && h.agents[id].NexusVMID == ""
		h.mu.RUnlock()
		if !hasSpec {
			writeHiveError(w, http.StatusNotFound, "not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"cores": 1})
	})

	mux.HandleFunc("GET /v1/directory/teams", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		list, digests := h.teams, h.teamDigests
		h.mu.RUnlock()
		if list == nil {
			writeHiveError(w, http.StatusNotFound, "not found")
			return
		}
		raw, _ := json.Marshal([]any{list, digests})
		etag := fmt.Sprintf("dir-%x", sha256.Sum256(raw))
		w.Header().Set("ETag", strconv.Quote(etag))
		if r.Header.Get("If-None-Match") == strconv.Quote(etag) {
			h.mu.Lock()
			h.teamsUnchanged++
			h.mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		dir := map[string]any{"etag": etag, "teams": list, "team_count": len(list)}
		if n := len(digests); n > 0 {
			dir["directory_epoch"], dir["team_creation_watermark"], dir["team_creation_digest"] = teamEpoch, strconv.Itoa(n-1), digests[n-1]
		}
		writeJSON(w, http.StatusOK, dir)
	})
	mux.HandleFunc("GET /v1/directory/teams/history-checkpoint", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		digests := h.teamDigests
		h.mu.RUnlock()
		seq, err := strconv.Atoi(r.URL.Query().Get("seq"))
		if err != nil || seq < 0 || seq >= len(digests) {
			writeHiveError(w, http.StatusNotFound, "not found")
			return
		}
		tip := len(digests) - 1
		writeJSON(w, http.StatusOK, map[string]any{
			"directory_epoch": teamEpoch, "team_creation_watermark": strconv.Itoa(tip), "seq": strconv.Itoa(seq),
			"history_digest": digests[seq], "team_creation_digest": digests[tip],
		})
	})

	h.provisioningRoutes(mux)

	mux.HandleFunc("GET /v1/memory/review", func(w http.ResponseWriter, r *http.Request) {
		level, owner := r.URL.Query().Get("level"), r.URL.Query().Get("owner")
		h.mu.RLock()
		n, ok := h.memory[owner]
		h.mu.RUnlock()
		if !ok {
			n = 1
		}
		docs := []map[string]any{}
		for i := range n {
			docs = append(docs, map[string]any{"id": fmt.Sprintf("doc_%s_%d", owner, i), "level": level, "owner_id": owner})
		}
		writeJSON(w, http.StatusOK, map[string]any{"level": level, "owner_id": owner, "documents": docs, "unreadable": 0})
	})

	mux.HandleFunc("POST /v1/agents/claim", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Role            string `json:"role"`
			Project         string `json:"project"`
			WorkflowID      string `json:"workflow_id"`
			LeaseTTLSeconds int    `json:"lease_ttl_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeHiveError(w, http.StatusBadRequest, "bad json")
			return
		}
		h.mu.Lock()
		h.claimCalls++
		var picked string
		for _, meta := range h.poolMeta {
			if h.pool[meta.ID] == nil {
				picked = meta.ID
				break
			}
		}
		if picked == "" {
			h.mu.Unlock()
			writeHumaError(w, http.StatusConflict, "agent pool exhausted")
			return
		}
		expiry := time.Now().UTC().Add(time.Duration(body.LeaseTTLSeconds) * time.Second)
		h.pool[picked] = &poolState{
			role: body.Role, project: body.Project,
			workflowID: body.WorkflowID, leaseExpiresAt: expiry,
		}
		var meta PoolAgent
		for _, m := range h.poolMeta {
			if m.ID == picked {
				meta = m
				break
			}
		}
		meta.AssignedRole = body.Role
		meta.CurrentProject = body.Project
		meta.CurrentWorkflowID = body.WorkflowID
		meta.LeaseExpiresAt = expiry
		h.mu.Unlock()
		writeJSON(w, http.StatusOK, meta)
	})

	mux.HandleFunc("POST /v1/agents/{id}/release", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			WorkflowID string `json:"workflow_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.mu.Lock()
		h.releaseCalls++
		st, ok := h.pool[id]
		if !ok {
			h.mu.Unlock()
			writeHumaError(w, http.StatusNotFound, "agent not found")
			return
		}
		if st == nil || st.workflowID != body.WorkflowID {
			h.mu.Unlock()
			writeHumaError(w, http.StatusConflict, "workflow id mismatch")
			return
		}
		h.pool[id] = nil
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /v1/agents/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var body struct {
			WorkflowID      string `json:"workflow_id"`
			LeaseTTLSeconds int    `json:"lease_ttl_seconds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.mu.Lock()
		h.renewCalls++
		st, ok := h.pool[id]
		if !ok {
			h.mu.Unlock()
			writeHumaError(w, http.StatusNotFound, "agent not found")
			return
		}
		if st == nil || st.workflowID != body.WorkflowID {
			h.mu.Unlock()
			writeHumaError(w, http.StatusConflict, "workflow id mismatch")
			return
		}
		st.leaseExpiresAt = time.Now().UTC().Add(time.Duration(body.LeaseTTLSeconds) * time.Second)
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /v1/agents/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1/agents/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		h.mu.RLock()
		a, ok := h.agents[id]
		h.mu.RUnlock()
		if !ok {
			writeHiveError(w, http.StatusNotFound, "agent not found")
			return
		}
		writeJSON(w, http.StatusOK, a)
	})

	mux.HandleFunc("GET /v1/roles/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		h.mu.RLock()
		role, ok := h.roles[id]
		h.mu.RUnlock()
		if !ok {
			writeHiveError(w, http.StatusNotFound, "role not found")
			return
		}
		writeJSON(w, http.StatusOK, role)
	})

	mux.HandleFunc("GET /v1/agents", func(w http.ResponseWriter, r *http.Request) {
		teamID := r.URL.Query().Get("team_id")
		h.mu.RLock()
		out := make([]HiveAgent, 0, len(h.agents))
		for _, a := range h.agents {
			if teamID == "" || a.TeamID == teamID {
				out = append(out, a.HiveAgent)
			}
		}
		h.mu.RUnlock()
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("GET /v1/model-issues", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		code, body := h.modelIssuesCode, h.modelIssues
		h.mu.RUnlock()
		switch code {
		case 0:
			writeHiveError(w, http.StatusNotFound, "no such endpoint")
		case http.StatusOK:
			writeJSON(w, code, body)
		default:
			writeHiveError(w, code, "refused")
		}
	})

	mux.HandleFunc("GET /v1/fleet/pause", func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		body := h.pause
		h.mu.RUnlock()
		if body == nil {
			writeHiveError(w, http.StatusNotFound, "no such endpoint")
			return
		}
		writeJSON(w, http.StatusOK, body)
	})
	mux.HandleFunc("GET /v1/fleet/pause/watch", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseUint(r.URL.Query().Get("after_revision"), 10, 64)
		if err != nil {
			writeHiveError(w, http.StatusBadRequest, "after_revision")
			return
		}
		h.mu.RLock()
		rev, changed := h.pauseRev, h.pauseChanged
		h.mu.RUnlock()
		if rev <= after {
			select {
			case <-changed:
			case <-r.Context().Done():
				return
			}
		}
		h.mu.RLock()
		body := h.pause
		h.mu.RUnlock()
		writeJSON(w, http.StatusOK, body)
	})

	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "healthy", "checks": []any{}})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("fake_hive: listen: " + err.Error())
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	return "http://" + ln.Addr().String(), func() { srv.Close() }
}

func writeHiveError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeHumaError(w http.ResponseWriter, code int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"detail": detail})
}

// writeJSON is shared with fake_sharkfin.go.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
