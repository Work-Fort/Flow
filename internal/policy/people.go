// SPDX-License-Identifier: Apache-2.0
package policy

import "slices"

// Credential is one way in which a principal calls Flow, as rules see it.
type Credential struct {
	Subject  string
	Username string
	// Groups and Project are those of an API key.
	Groups  []string
	Project string
	// External callers are never bootstrap admins.
	External bool
}

// person is a principal with everything it can sign in with.
type person struct {
	name        string
	credentials []Credential
}

// People are the principals that Flow knows, each under one name.
type People struct {
	list []*person
	// byName also finds a person by the names in their credentials.
	byName map[string]*person
}

// Has reports whether name already stands for someone.
func (p *People) Has(name string) bool { return p.byName[name] != nil }

// Add adds a principal, or more credentials of the one that name stands for.
func (p *People) Add(name string, credentials ...Credential) {
	if p.byName == nil {
		p.byName = map[string]*person{}
	}
	who := p.byName[name]
	if who == nil {
		who = &person{name: name}
		p.byName[name] = who
		p.list = append(p.list, who)
	}
	who.credentials = append(who.credentials, credentials...)
	for _, c := range credentials {
		for _, alias := range []string{c.Subject, c.Username} {
			if alias != "" && p.byName[alias] == nil {
				p.byName[alias] = who
			}
		}
	}
}

// lookup returns the person that name stands for. An unknown name is someone
// who has not signed in yet. "*" is anyone at all, and "<prefix>*" any subject
// with that prefix.
func (p *People) lookup(name string) *person {
	if who := p.byName[name]; who != nil {
		return who
	}
	c := Credential{Subject: name, Username: name}
	switch kind, prefix := classify(name); kind {
	case entryAny:
		c = Credential{}
	case entryPrefix:
		// No exact entry can name this, so only prefixes that cover all of it do.
		c = Credential{Subject: prefix + "\x00"}
	}
	return &person{name: name, credentials: []Credential{c}}
}

// withNamed returns everyone in p and everyone that pol or bootstrap names, by
// name or prefix ("*" too), without groups and teams.
func (p *People) withNamed(pol *Policy, bootstrap []string) []*person {
	out := slices.Clone(p.list)
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] && !p.Has(name) {
			seen[name] = true
			out = append(out, p.lookup(name))
		}
	}
	for _, name := range bootstrap {
		add(name)
	}
	if pol == nil {
		add(wildcardPrincipal)
		return out
	}
	for _, members := range pol.Groups {
		for _, name := range members {
			if kind, _ := classify(name); kind == entryExact && !isTeam(name) {
				add(name)
			}
		}
	}
	for _, r := range pol.Flow {
		for _, entry := range r.Principals {
			if kind, _ := classify(entry); kind != entryGroup && kind != entryInvalid && !isTeam(entry) {
				add(entry)
			}
		}
	}
	return out
}
