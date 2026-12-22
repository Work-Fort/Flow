// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
)

const extraIssuersKey = "oidc-extra-issuers"

// extraIssuer is one entry of --oidc-extra-issuers.
type extraIssuer struct {
	Issuer         string   `json:"issuer"`
	JWKSURL        string   `json:"jwks_url"`
	ClientID       string   `json:"client_id"`
	Audiences      []string `json:"audiences"`
	GroupsClaim    string   `json:"groups_claim"`
	CACert         string   `json:"ca_cert"`
	JWKSCacheFile  string   `json:"jwks_cache_file"`
	SubjectPrefix  string   `json:"subject_prefix"`
	UsernamePrefix string   `json:"username_prefix"`
	GroupsPrefix   string   `json:"groups_prefix"`
}

// resolveExtraIssuers decodes raw, the value of --oidc-extra-issuers: a JSON
// string (flag, environment) or a list (config file).
func resolveExtraIssuers(raw any, main flowauth.OIDCConfig) ([]flowauth.OIDCConfig, error) {
	fail := func(err error) ([]flowauth.OIDCConfig, error) {
		return nil, fmt.Errorf("--%s: %w", extraIssuersKey, err)
	}
	var data []byte
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case string:
		data = []byte(strings.TrimSpace(v))
	default:
		var err error
		if data, err = json.Marshal(v); err != nil {
			return fail(err)
		}
	}
	if len(data) == 0 {
		return nil, nil
	}
	var entries []extraIssuer
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return fail(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fail(errors.New("unexpected data after the list"))
	}
	if len(entries) > 0 && main.Issuer == "" {
		return fail(errors.New("needs a main issuer (--oidc-issuer)"))
	}
	caches := map[string]bool{main.CacheFile: true}
	out := make([]flowauth.OIDCConfig, 0, len(entries))
	for i, e := range entries {
		issuer := strings.TrimSpace(e.Issuer)
		if issuer == "" {
			return fail(fmt.Errorf("entry %d has no issuer", i+1))
		}
		// Without an audience, tokens this issuer made for any other app
		// would be accepted.
		if strings.TrimSpace(e.ClientID+strings.Join(e.Audiences, "")) == "" {
			return fail(fmt.Errorf("issuer %s needs a client_id or audiences", issuer))
		}
		if e.JWKSCacheFile != "" && caches[e.JWKSCacheFile] {
			return fail(fmt.Errorf("issuer %s needs its own jwks_cache_file", issuer))
		}
		caches[e.JWKSCacheFile] = true
		out = append(out, flowauth.OIDCConfig{
			Issuer: issuer, JWKSURL: e.JWKSURL, ClientID: e.ClientID, Audiences: e.Audiences,
			GroupsClaim: e.GroupsClaim, CACertPath: e.CACert, CacheFile: e.JWKSCacheFile,
			Namespace: &flowauth.Namespace{
				SubjectPrefix:  orDefault(e.SubjectPrefix, "tester:"),
				UsernamePrefix: orDefault(e.UsernamePrefix, "t-"),
				GroupsPrefix:   orDefault(e.GroupsPrefix, "tester:"),
			},
		})
	}
	return out, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
