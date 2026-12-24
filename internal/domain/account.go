// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

// AuthShareDir is where a worker finds the sign-in folder of its account, as
// AuthShareDir/<credential_ref>. The account's keeper replaces AuthTokenFile in
// it whenever it renews the sign-in.
const (
	AuthShareDir  = "/run/workfort-auth"
	AuthTokenFile = "access-token"
)

// AccountKind says how a local worker uses an account from Hive: which program
// it runs, and which file in the account's folder is its sign-in. Login kinds
// (Claude, Antigravity and Copilot) run under adjutant-acp and have their folders in
// the login keeper's parent folder; the others, under adjutant-native, in the
// auth keeper's.
type AccountKind struct {
	// Harness is the harness of Hive's dispatch profile; "" for adjutant-native.
	Harness string
	// File is the sign-in file in the account's folder.
	File string
	// Login is true for the kinds of the login keeper.
	Login bool
}

// NativeAccountKind is the kind of ChatGPT and every other adjutant-native account.
var NativeAccountKind = AccountKind{File: AuthTokenFile}

// loginAccountKinds is the one table of the kinds that run under adjutant-acp
// with the login keeper's folder. Anything not in it is not delivered.
var loginAccountKinds = []AccountKind{
	{Harness: "agy", File: "antigravity-oauth-token", Login: true},
	{Harness: "claude-agent-acp", File: ".credentials.json", Login: true},
	{Harness: "copilot", File: "github-token", Login: true},
}

// AccountKindOf returns the kind of a candidate's profile, or false if Flow
// cannot deliver it to a local worker.
func AccountKindOf(p CandidateProfile) (AccountKind, bool) {
	switch p.Runtime {
	case "", "native", "adjutant-native":
		return NativeAccountKind, true
	case "adjutant-acp":
		if p.Harness == "" {
			return AccountKind{}, false
		}
		return AccountKindByHarness(p.Harness)
	}
	return AccountKind{}, false
}

// AccountKindByHarness returns the kind with this harness; "" is the native kind.
func AccountKindByHarness(harness string) (AccountKind, bool) {
	if harness == "" {
		return NativeAccountKind, true
	}
	for _, k := range loginAccountKinds {
		if k.Harness == harness {
			return k, true
		}
	}
	return AccountKind{}, false
}

// WorkerAccount is the account, from Hive, that a local worker or persistent
// agent runs on. The runtime mounts only this account's sign-in folder,
// read-only, at AuthShareDir/<CredentialRef>.
type WorkerAccount struct {
	CandidateID   string
	CredentialRef string
	// Harness is the account kind's (see AccountKind); "" for adjutant-native.
	Harness string
	// RejectedAt is when a worker found that the account's sign-in does not
	// work; zero if none did. Only a newer token is worth another try.
	RejectedAt time.Time
}

// SignInShares are the accounts that turned out to need a sign-in for a work
// item, by their folder: <parent share>/<credential_ref> on the cluster, and
// <credential_ref> in local mode. The value is when the sign-in did not work.
// It is zero on the cluster, where Flow cannot see whether a token was renewed
// since.
type SignInShares map[string]time.Time

// Has reports whether folder's account needs a sign-in.
func (s SignInShares) Has(folder string) bool { _, ok := s[folder]; return ok }

// With returns a copy of s with folder.
func (s SignInShares) With(folder string, at time.Time) SignInShares {
	out := maps.Clone(s)
	if out == nil {
		out = SignInShares{}
	}
	out[folder] = at
	return out
}

// MarshalJSON writes a list of folders as long as no entry has a time, and an
// object otherwise.
func (s SignInShares) MarshalJSON() ([]byte, error) {
	for _, at := range s {
		if !at.IsZero() {
			return json.Marshal(map[string]time.Time(s))
		}
	}
	return json.Marshal(append([]string{}, slices.Sorted(maps.Keys(s))...))
}

// UnmarshalJSON reads both forms.
func (s *SignInShares) UnmarshalJSON(raw []byte) error {
	var folders []string
	if err := json.Unmarshal(raw, &folders); err != nil {
		return json.Unmarshal(raw, (*map[string]time.Time)(s))
	}
	*s = nil
	for _, f := range folders {
		*s = s.With(f, time.Time{})
	}
	return nil
}

// AccountSignInError means that none of the accounts a start could use is
// signed in. Accounts are their folders, as in SignInShares.
type AccountSignInError struct {
	Accounts []string
}

func (e *AccountSignInError) Error() string {
	var names []string
	for _, folder := range e.Accounts {
		names = append(names, "`"+folder[strings.LastIndex(folder, "/")+1:]+"`")
	}
	if len(names) == 1 {
		return "account " + names[0] + " needs a sign-in"
	}
	return "accounts " + strings.Join(names, ", ") + " need a sign-in"
}

// AccountLauncher is an optional WorkerLauncher extension for runtimes that
// give workers and persistent agents an account from Hive.
//
// Hive only knows a worker once a key was minted for it. So both calls mint the
// keys first, then call choose, and then start the first of the returned specs
// whose account is signed in. The specs may differ in what comes with the
// account or agent provider, and in nothing else. When nothing starts, the keys
// are revoked again. An error from choose is returned as it is, and
// *AccountSignInError means that no account is signed in.
type AccountLauncher interface {
	// UsesAccounts reports whether the runtime knows where any sign-in folders
	// are.
	UsesAccounts() bool
	// AccountSetting returns the setting that names the parent folder of kind's
	// accounts, and whether it is set.
	AccountSetting(kind AccountKind) (flag string, set bool)
	// SpawnWorkerWithAccount is SpawnWorker with choose. It returns the spec
	// that was started. A running worker is returned without calling choose,
	// with its account in the handle and base as the spec.
	SpawnWorkerWithAccount(ctx context.Context, base WorkerSpec, choose func(context.Context) ([]WorkerSpec, error)) (WorkerHandle, WorkerSpec, error)
	// CreateAgentWithAccount is AgentRuntime.CreateAgent with choose. If the
	// agent has a stopped container, and so has keys, choose is called before
	// new ones are minted. An error from it then leaves that container as it is.
	CreateAgentWithAccount(ctx context.Context, base AgentContainerSpec, choose func(context.Context) ([]AgentContainerSpec, error)) (WakeAgentResult, error)
	// AccountSignedIn reports whether a worker from image could start on the
	// account now. It only looks at the token file's metadata.
	AccountSignedIn(ctx context.Context, image string, account WorkerAccount) (bool, error)
}
