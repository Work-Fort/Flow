// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// NexusCredential is a slot that Flow can have a credential for Nexus in, never
// the credential itself. The values are those of workfort.flow.v1.NexusCredential.
type NexusCredential int

const (
	NexusCredentialNone NexusCredential = iota + 1
	NexusCredentialWorkerKey
	NexusCredentialJobsKey
	NexusCredentialServiceToken
	NexusCredentialClientCertificate
)

// NexusPurpose is what Flow uses a Nexus for. The values are those of
// workfort.flow.v1.NexusPurpose.
type NexusPurpose int

const (
	NexusPurposeWorkers NexusPurpose = iota + 1
	NexusPurposeJobs
	NexusPurposeReplay
)

// NexusPurposes lists every purpose, in order.
var NexusPurposes = []NexusPurpose{NexusPurposeWorkers, NexusPurposeJobs, NexusPurposeReplay}

// NexusCredentials are the credentials that this run of Flow sends for each
// purpose. A purpose without a credential has NexusCredentialNone.
type NexusCredentials map[NexusPurpose][]NexusCredential

// TrustedNexusOrigin approves one origin for one credential and one purpose.
type TrustedNexusOrigin struct {
	URL        string
	Credential NexusCredential
	Purpose    NexusPurpose
}

// Canonical returns o with its URL in the canonical form.
func (o TrustedNexusOrigin) Canonical() (TrustedNexusOrigin, error) {
	u, ok := CanonicalNexusURL(o.URL)
	switch {
	case !ok:
		return o, fmt.Errorf("%w: url of an approval: %s", ErrValidation, nexusOriginRule)
	case o.Credential < NexusCredentialNone || o.Credential > NexusCredentialClientCertificate:
		return o, fmt.Errorf("%w: credential of an approval is missing or not known", ErrValidation)
	case o.Purpose < NexusPurposeWorkers || o.Purpose > NexusPurposeReplay:
		return o, fmt.Errorf("%w: purpose of an approval is missing or not known", ErrValidation)
	}
	o.URL = u
	return o, nil
}

// SortNexusOrigins orders approvals by URL, purpose and credential.
func SortNexusOrigins(list []TrustedNexusOrigin) {
	slices.SortFunc(list, func(a, b TrustedNexusOrigin) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.Purpose, b.Purpose), cmp.Compare(a.Credential, b.Credential))
	})
}

// MissingNexusApprovals returns the credentials in use for the purpose that url
// isn't approved for, in order.
func MissingNexusApprovals(origins []TrustedNexusOrigin, uses NexusCredentials, url string, purpose NexusPurpose) []NexusCredential {
	list := uses[purpose]
	if len(list) == 0 {
		list = []NexusCredential{NexusCredentialNone}
	}
	return slices.DeleteFunc(slices.Clone(list), func(c NexusCredential) bool {
		return slices.Contains(origins, TrustedNexusOrigin{URL: url, Credential: c, Purpose: purpose})
	})
}

// SeedNexusOrigins returns the first approvals: the servers of s with the
// credentials in use for what they are used for. A node that takes no jobs isn't
// approved for replays, which would give it the credential for jobs.
func SeedNexusOrigins(s NexusSettings, uses NexusCredentials) []TrustedNexusOrigin {
	var out []TrustedNexusOrigin
	add := func(url string, purpose NexusPurpose) {
		for _, c := range MissingNexusApprovals(out, uses, url, purpose) {
			out = append(out, TrustedNexusOrigin{URL: url, Credential: c, Purpose: purpose})
		}
	}
	for _, u := range s.URLs {
		add(u, NexusPurposeWorkers)
	}
	for _, u := range s.JobURLs() {
		add(u, NexusPurposeJobs)
		add(u, NexusPurposeReplay)
	}
	SortNexusOrigins(out)
	return out
}

// NexusOriginsState is what the database holds.
type NexusOriginsState struct {
	Origins   []TrustedNexusOrigin
	Revision  uint64 // 1 for the seed
	UpdatedAt time.Time
	UpdatedBy string // empty for the seed
}

// NexusOriginsPatch is a requested change.
type NexusOriginsPatch struct {
	ExpectedRevision uint64
	Add, Remove      []TrustedNexusOrigin
}

// Canonical checks the patch by itself and puts its URLs in the canonical form.
func (p NexusOriginsPatch) Canonical() (NexusOriginsPatch, error) {
	out := NexusOriginsPatch{ExpectedRevision: p.ExpectedRevision}
	for _, l := range []struct {
		from []TrustedNexusOrigin
		to   *[]TrustedNexusOrigin
	}{{p.Add, &out.Add}, {p.Remove, &out.Remove}} {
		for _, o := range l.from {
			c, err := o.Canonical()
			if err != nil {
				return out, err
			}
			*l.to = append(*l.to, c)
		}
	}
	for _, o := range out.Add {
		if slices.Contains(out.Remove, o) {
			return out, fmt.Errorf("%w: an approval is in both add and remove", ErrValidation)
		}
	}
	return out, nil
}

// Apply returns the approvals after p, which has to be canonical, and whether
// they differ.
func (p NexusOriginsPatch) Apply(cur NexusOriginsState) ([]TrustedNexusOrigin, bool, error) {
	if p.ExpectedRevision == 0 || p.ExpectedRevision != cur.Revision {
		return nil, false, ErrStaleRevision
	}
	next := slices.DeleteFunc(slices.Clone(cur.Origins), func(o TrustedNexusOrigin) bool { return slices.Contains(p.Remove, o) })
	changed := len(next) != len(cur.Origins)
	for _, o := range p.Add {
		if !slices.Contains(next, o) {
			next, changed = append(next, o), true
		}
	}
	SortNexusOrigins(next)
	return next, changed, nil
}

// NexusOriginsUpdate is a change to store together with its audit event.
type NexusOriginsUpdate struct {
	Origins   []TrustedNexusOrigin
	UpdatedAt time.Time
	UpdatedBy string
	Audit     *AuditEvent
}

// NexusOriginsStore keeps the approvals. RuntimeSettingsStore seeds them.
type NexusOriginsStore interface {
	// GetNexusOrigins returns ErrNotFound until the approvals are seeded.
	GetNexusOrigins(ctx context.Context) (*NexusOriginsState, error)
	// ChangeNexusOrigins is ChangeRuntimeSettings for the approvals.
	ChangeNexusOrigins(ctx context.Context, decide func(cur NexusOriginsState) (*NexusOriginsUpdate, error)) (*NexusOriginsState, *AuditEvent, error)
}

var (
	// ErrNexusBlocked means that Flow sent nothing, because the server isn't
	// approved for the credentials and the purpose. It comes with
	// ErrRuntimeUnavailable, as an approval can end it.
	ErrNexusBlocked = errors.New("the Nexus server is not approved for the credentials in use")
	// ErrUntrustedOrigin means that a changed setting has a server that isn't
	// approved for its use.
	ErrUntrustedOrigin = errors.New("has a server that is not approved for the credentials in use")
	// ErrSettingInUse means that a change takes away what is still referred to.
	ErrSettingInUse = errors.New("still in use by an active run or job, or by the config of an instance or template")
)

const nexusOriginRule = "it must be an http or https origin: scheme, host and optional port, without user, path, query or fragment"

var (
	nexusOriginRE  = regexp.MustCompile(`^([hH][tT][tT][pP][sS]?)://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9._-]+)(?::([1-9][0-9]{0,4}))?/?$`)
	nexusHostRE    = regexp.MustCompile(`^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?(?:\.[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?)*$`)
	nexusNumericRE = regexp.MustCompile(`(?:^|\.)(?:[0-9]+|0x[0-9a-f]*)$`)
)

// CanonicalNexusURL returns the form in which the origin u is stored and compared,
// and whether u is an origin at all. The rules are those of "Nexus destinations"
// in workfort/flow/v1/runtime_settings.proto.
func CanonicalNexusURL(u string) (string, bool) {
	m := nexusOriginRE.FindStringSubmatch(u)
	if m == nil {
		return "", false
	}
	scheme, host, port := strings.ToLower(m[1]), strings.ToLower(m[2]), m[3]
	if n, _ := strconv.Atoi(port); n > 65535 {
		return "", false
	}
	literal, isV6 := strings.CutPrefix(host, "[")
	switch {
	case isV6:
		ip, err := netip.ParseAddr(strings.TrimSuffix(literal, "]"))
		if err != nil || !ip.Is6() || ip.Is4In6() {
			return "", false
		}
		host = "[" + ip.String() + "]"
	case nexusNumericRE.MatchString(host): // some clients read it as an IPv4 address
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is4() {
			return "", false
		}
	case len(host) > 253 || !nexusHostRE.MatchString(host):
		return "", false
	}
	if port == "" || scheme == "http" && port == "80" || scheme == "https" && port == "443" {
		return scheme + "://" + host, true
	}
	return scheme + "://" + host + ":" + port, true
}
