// SPDX-License-Identifier: Apache-2.0

// Package localseed reads the file that sets Flow up on its first start in
// local mode (format workfort.local-seed/v1).
//
// The file holds plaintext keys, so no error or log line here may repeat a
// value from it. Errors name the field instead.
package localseed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

const (
	schemaV1    = "workfort.local-seed/v1"
	serviceName = "flow"
	maxFileSize = 1 << 20

	roleSuperAdmin = "super_admin"
	roleAdmin      = "admin"
	// roleAgentRuntime may only start and stop persistent agents. It is for Hive.
	roleAgentRuntime = "agent-runtime"

	// actor is recorded on the policy revision and its audit event.
	actor = "local-seed"
)

// Peers are the services whose seeded access Flow uses.
var Peers = []string{"sharkfin", "hive", "combine"}

// workerCapabilities are what a local worker may do, on every project.
var workerCapabilities = []string{
	"project:read", "template:read", "instance:read", "work_item:read", "work_item:write", "vocabulary:read",
}

type document struct {
	Schema  string `json:"schema"`
	Service string `json:"service"`
	OIDC    struct {
		Issuer   string `json:"issuer"`
		JWKSURL  string `json:"jwks_url"`
		Audience string `json:"audience"`
		ClientID string `json:"client_id"`
	} `json:"oidc"`
	Human struct {
		Sub  string `json:"sub"`
		Role string `json:"role"`
	} `json:"human"`
	Identities   []identity `json:"identities"`
	WorkerPolicy struct {
		PrincipalPrefix string `json:"principal_prefix"`
		Role            string `json:"role"`
	} `json:"worker_policy"`
	// Decoded one by one, so that unknown peers may have any shape.
	Peers map[string]json.RawMessage `json:"peers"`
}

type identity struct {
	Username string   `json:"username"`
	Role     string   `json:"role"`
	Keys     []string `json:"keys"`
}

// Load reads and validates the seed at path. The error wraps fs.ErrNotExist
// when there is no file.
func Load(path string) (*domain.LocalSeed, error) {
	data, err := readPrivate(path)
	if err != nil {
		return nil, fmt.Errorf("seed file %s: %w", path, err)
	}
	seed, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("seed file %s: %w", path, err)
	}
	return seed, nil
}

func readPrivate(path string) ([]byte, error) {
	// O_NONBLOCK: opening a FIFO must not hang. The checks use the open file,
	// so it cannot be swapped between check and read.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err // the caller adds the path
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, errors.New("cannot be inspected")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("must be a regular file")
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, fmt.Errorf("must not be accessible by group or others (mode %04o)", mode)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("is larger than %d bytes", maxFileSize)
	}
	return data, nil
}

// decode unmarshals data without passing on encoding/json's messages, which
// quote the input.
func decode(data []byte, dst any) error {
	err := json.Unmarshal(data, dst)
	var syntax *json.SyntaxError
	var wrongType *json.UnmarshalTypeError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &syntax):
		return fmt.Errorf("invalid JSON at byte %d", syntax.Offset)
	case errors.As(err, &wrongType):
		return fmt.Errorf("wrong JSON type at byte %d", wrongType.Offset)
	default:
		return errors.New("invalid JSON")
	}
}

func parse(data []byte) (*domain.LocalSeed, error) {
	// The version decides how the rest is read.
	var head struct {
		Schema string `json:"schema"`
	}
	if err := decode(data, &head); err != nil {
		return nil, err
	}
	if head.Schema != schemaV1 {
		return nil, fmt.Errorf("schema must be %q", schemaV1)
	}
	var doc document
	if err := decode(data, &doc); err != nil {
		return nil, err
	}
	if doc.Service != serviceName {
		return nil, fmt.Errorf("service must be %q", serviceName)
	}
	if err := checkURL("oidc.issuer", doc.OIDC.Issuer); err != nil {
		return nil, err
	}
	if err := checkURL("oidc.jwks_url", doc.OIDC.JWKSURL); err != nil {
		return nil, err
	}
	if strings.TrimSpace(doc.OIDC.Audience) == "" {
		return nil, errors.New("oidc.audience is required")
	}
	if err := checkName("human.sub", doc.Human.Sub); err != nil {
		return nil, err
	}
	if doc.Human.Role != roleSuperAdmin {
		return nil, fmt.Errorf("human.role must be %q", roleSuperAdmin)
	}
	if doc.WorkerPolicy.PrincipalPrefix != domain.LocalWorkerPrincipalPrefix {
		return nil, fmt.Errorf("worker_policy.principal_prefix must be %q", domain.LocalWorkerPrincipalPrefix)
	}
	if doc.WorkerPolicy.Role != domain.LocalWorkerRole {
		return nil, fmt.Errorf("worker_policy.role must be %q", domain.LocalWorkerRole)
	}

	keys, byRole, err := readIdentities(doc.Identities, doc.Human.Sub)
	if err != nil {
		return nil, err
	}
	peers, err := readPeers(doc.Peers)
	if err != nil {
		return nil, err
	}
	rev, event, err := policy.FirstRevision(initialPolicy(doc.Human.Sub, byRole), policy.RevisionSeed, actor, "Imported from the local-mode seed")
	if err != nil {
		return nil, errors.New("cannot build a valid policy")
	}
	return &domain.LocalSeed{
		Policy: rev,
		Audit:  event,
		Keys:   keys,
		Settings: domain.LocalSettings{
			OIDCIssuer:   doc.OIDC.Issuer,
			OIDCJWKSURL:  doc.OIDC.JWKSURL,
			OIDCAudience: doc.OIDC.Audience,
			OIDCClientID: doc.OIDC.ClientID,
			Peers:        peers,
		},
	}, nil
}

// identityRoles are the roles this version knows.
var identityRoles = []string{roleAdmin, domain.LocalWorkerRole, roleAgentRuntime}

// readIdentities returns the hashed keys and the names that hold each role. It
// skips identities with an unknown role, so that a newer seed does not keep
// Flow from starting; what else they hold must still be valid.
func readIdentities(ids []identity, humanSub string) ([]*domain.APIKey, map[string][]string, error) {
	var keys []*domain.APIKey
	byRole := map[string][]string{}
	names, seen := map[string]bool{}, map[string]bool{}
	now := time.Now().UTC()
	for i, id := range ids {
		at := fmt.Sprintf("identities[%d]", i)
		if err := checkName(at+".username", id.Username); err != nil {
			return nil, nil, err
		}
		if id.Username == humanSub {
			return nil, nil, fmt.Errorf("%s.username must differ from human.sub", at)
		}
		if names[id.Username] {
			return nil, nil, fmt.Errorf("%s.username is a duplicate", at)
		}
		names[id.Username] = true
		known := slices.Contains(identityRoles, id.Role)
		if known {
			byRole[id.Role] = append(byRole[id.Role], id.Username)
		} else {
			// Only the field: the values could be misplaced keys.
			log.Warn("seed: ignoring identity with an unknown role", "field", at+".role")
		}
		for j, key := range id.Keys {
			if !flowauth.IsGeneratedKeyFormat(key) {
				return nil, nil, fmt.Errorf("%s.keys[%d] must be %s followed by 64 lowercase hex digits", at, j, flowauth.KeyPrefix)
			}
			if seen[key] {
				return nil, nil, fmt.Errorf("%s.keys[%d] is a duplicate", at, j)
			}
			seen[key] = true
			if !known {
				continue
			}
			keyID, hash := flowauth.IdentifyKey(key)
			// No groups: rights come from the rule naming the identity.
			keys = append(keys, &domain.APIKey{
				ID: keyID, Name: id.Username, Principal: id.Username, Groups: []string{}, KeyHash: hash, CreatedAt: now,
			})
		}
	}
	return keys, byRole, nil
}

// peerNameRe is what an ignored peer's name must look like to be logged.
var peerNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func readPeers(raw map[string]json.RawMessage) (map[string]domain.LocalPeer, error) {
	out := map[string]domain.LocalPeer{}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		if !slices.Contains(Peers, name) {
			if !peerNameRe.MatchString(name) {
				name = "(invalid name)"
			}
			log.Warn("seed: ignoring unknown peer", "peer", name)
			continue
		}
		at := "peers." + name
		var p struct {
			BaseURL      string   `json:"base_url"`
			AdminKey     string   `json:"admin_key"`
			WorkerScopes []string `json:"worker_scopes"`
		}
		if err := decode(raw[name], &p); err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		if err := checkURL(at+".base_url", p.BaseURL); err != nil {
			return nil, err
		}
		if p.AdminKey == "" || strings.ContainsFunc(p.AdminKey, notTokenChar) {
			return nil, fmt.Errorf("%s.admin_key must be a non-empty token", at)
		}
		if len(p.WorkerScopes) == 0 {
			return nil, fmt.Errorf("%s.worker_scopes must not be empty", at)
		}
		for i, s := range p.WorkerScopes {
			if s == "" || strings.ContainsFunc(s, notTokenChar) {
				return nil, fmt.Errorf("%s.worker_scopes[%d] is invalid", at, i)
			}
		}
		out[name] = domain.LocalPeer{BaseURL: p.BaseURL, AdminKey: domain.Secret(p.AdminKey), WorkerScopes: p.WorkerScopes}
	}
	return out, nil
}

func notTokenChar(r rune) bool { return r <= ' ' || r > '~' }

func checkURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must be a plain http(s) URL", field)
	}
	return nil
}

// checkName accepts names that a policy rule matches exactly: one read as "*",
// a prefix or a group would give its rights to others.
func checkName(field, name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%s is required", field)
	case strings.Contains(name, "*") || strings.HasPrefix(name, "group:") ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }):
		return fmt.Errorf("%s is not a valid principal name", field)
	case strings.HasPrefix(name, domain.LocalWorkerPrincipalPrefix):
		return fmt.Errorf("%s must not start with %q", field, domain.LocalWorkerPrincipalPrefix)
	}
	return nil
}

// localWorkerRuleID names the seed's rule for local workers.
const localWorkerRuleID = "seed-local-worker"

// SeededWorkers returns the names that rev, the policy a seed wrote, gives the
// local-worker role, without the local workers' name prefix. It returns nil
// for revisions that no seed wrote: a later revision could name anyone in a
// rule of that ID.
func SeededWorkers(rev *domain.PolicyRevision) ([]string, error) {
	if rev == nil || rev.Source != policy.RevisionSeed {
		return nil, nil
	}
	var rules []policy.Rule
	if err := json.Unmarshal(rev.RulesJSON, &rules); err != nil {
		return nil, fmt.Errorf("read the seed's policy rules: %w", err)
	}
	var names []string
	for _, r := range rules {
		if r.ID != localWorkerRuleID {
			continue
		}
		for _, p := range r.Principals {
			if !strings.HasPrefix(p, domain.LocalWorkerPrincipalPrefix) {
				names = append(names, p)
			}
		}
	}
	return names, nil
}

func initialPolicy(humanSub string, byRole map[string][]string) *policy.Policy {
	p := &policy.Policy{Flow: []policy.Rule{
		{
			ID: "seed-super-admin", Description: "The local user", Project: "*",
			Principals: []string{humanSub}, Capabilities: []string{"*"},
		},
		{
			ID: localWorkerRuleID, Description: "Local workers", Project: "*",
			Principals:   append([]string{domain.LocalWorkerPrincipalPrefix + "*"}, byRole[domain.LocalWorkerRole]...),
			Capabilities: workerCapabilities,
		},
	}}
	if admins := byRole[roleAdmin]; len(admins) > 0 {
		var caps []string
		for _, c := range slices.Sorted(maps.Keys(policy.KnownCapabilities)) {
			switch c {
			case policy.CapPolicyOperate, policy.CapPolicySuperAdmin, policy.CapProviderManage,
				// Deprecated: these give nothing.
				policy.CapWebhookReceive, policy.CapAgentControlDelegate, policy.CapProvisioningDelegate,
				// Never for all projects.
				policy.CapAgentControlDelegateHold, policy.CapAgentControlDelegateRelease,
				policy.CapProvisioningDelegateCreate, policy.CapProvisioningDelegateCleanup:
			default:
				caps = append(caps, c)
			}
		}
		p.Flow = append(p.Flow, policy.Rule{
			ID: "seed-admin", Description: "Service administration", Project: "*",
			Principals: admins, Capabilities: caps,
		})
	}
	if names := byRole[roleAgentRuntime]; len(names) > 0 {
		p.Flow = append(p.Flow, policy.Rule{
			ID: "seed-agent-runtime", Description: "Starting and stopping persistent agents", Project: "*",
			Principals: names, Capabilities: []string{policy.CapRuntimeAgentsWrite},
		})
	}
	return p
}
