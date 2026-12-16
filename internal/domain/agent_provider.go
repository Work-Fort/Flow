// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// AgentProviderKind says which service runs the model and how a worker signs
// in to it.
type AgentProviderKind string

const (
	AgentProviderAnthropic        AgentProviderKind = "anthropic"
	AgentProviderOpenAICompatible AgentProviderKind = "openai_compatible"
	// Known, but refused for now: they need a sign-in instead of an API key.
	AgentProviderAntigravity   AgentProviderKind = "antigravity"
	AgentProviderGitHubCopilot AgentProviderKind = "github_copilot"
)

// Validate accepts the kinds that can be added.
func (k AgentProviderKind) Validate() error {
	switch k {
	case AgentProviderAnthropic, AgentProviderOpenAICompatible:
		return nil
	case AgentProviderAntigravity, AgentProviderGitHubCopilot:
		return fmt.Errorf("%w: kind %s is not supported yet", ErrValidation, k)
	}
	return fmt.Errorf("%w: kind must be %s or %s", ErrValidation, AgentProviderAnthropic, AgentProviderOpenAICompatible)
}

// AgentProviderAuth says how a worker sends the API key to an anthropic
// provider. Other kinds have none.
type AgentProviderAuth string

const (
	AgentProviderAuthAPIKey AgentProviderAuth = "api_key" // x-api-key header; the default
	AgentProviderAuthBearer AgentProviderAuth = "bearer"  // Authorization header, as many gateways expect
)

// AgentProviderStatus says whether workers can use a provider.
type AgentProviderStatus string

const (
	// AgentProviderReady does not mean that the provider accepts the key, only
	// that it has not rejected it since the last change or successful test.
	AgentProviderReady       AgentProviderStatus = "ready"
	AgentProviderKeyRejected AgentProviderStatus = "key_rejected"
)

// ProviderTestResult is the outcome of testing an agent provider.
type ProviderTestResult string

const (
	ProviderTestOK             ProviderTestResult = "ok"
	ProviderTestFailed         ProviderTestResult = "failed" // any other reason
	ProviderTestSignInRejected ProviderTestResult = "sign_in_rejected"
	ProviderTestModelNotFound  ProviderTestResult = "model_not_found"
	ProviderTestUnreachable    ProviderTestResult = "unreachable"
	ProviderTestLimitReached   ProviderTestResult = "limit_reached"
	ProviderTestToolMissing    ProviderTestResult = "tool_missing"
	ProviderTestTimeout        ProviderTestResult = "timeout"
)

// ProviderTestResultFor translates the exit code of a worker image's --check.
// The codes are a contract with Adjutant.
func ProviderTestResultFor(exitCode int) ProviderTestResult {
	switch exitCode {
	case 0:
		return ProviderTestOK
	case WorkerExitSignInRejected:
		return ProviderTestSignInRejected
	case 78:
		return ProviderTestModelNotFound
	case 79:
		return ProviderTestUnreachable
	case 80:
		return ProviderTestLimitReached
	case 81:
		return ProviderTestToolMissing
	case 82:
		return ProviderTestTimeout
	}
	return ProviderTestFailed
}

// anthropicHost serves Anthropic's own API, which always needs a key.
const anthropicHost = "api.anthropic.com"

// AgentProviderIDPrefix starts every provider ID. Names may not start with it,
// so that a reference is never ambiguous.
const AgentProviderIDPrefix = "prv_"

// Length limits of the provider settings.
const (
	maxProviderName    = 100
	maxProviderModel   = 200
	maxProviderBaseURL = 2048
)

// AgentProvider is an account with a model provider, or a local model server,
// that local workers may use.
type AgentProvider struct {
	ID      string
	Name    string
	Kind    AgentProviderKind
	Model   string
	BaseURL string // as entered; empty means the provider's own
	Auth    AgentProviderAuth
	CACert  string // PEM, or empty
	Secret  Secret // API key, or empty for a server that needs none
	// Generation increases whenever Secret is replaced, and whenever another
	// setting changes that can decide whether the provider accepts it: BaseURL,
	// Auth or CACert.
	Generation int64
	// Status is about the settings of the current Generation.
	Status          AgentProviderStatus
	StatusChangedAt time.Time
	IsDefault       bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// AgentProviderPatch changes the settings that are not nil. No error it causes
// quotes the secret or the URL.
type AgentProviderPatch struct {
	Name    *string
	Model   *string
	BaseURL *string
	Auth    *AgentProviderAuth // empty selects the default
	CACert  *string
	Secret  *Secret
}

// Apply changes a, or leaves it alone if the result would be invalid. A new
// Generation is ready again. The caller sets the timestamps.
func (p *AgentProviderPatch) Apply(a *AgentProvider) error {
	next := *a
	if p.Name != nil {
		next.Name = *p.Name
	}
	if p.Model != nil {
		next.Model = *p.Model
	}
	if p.BaseURL != nil {
		next.BaseURL = *p.BaseURL
	}
	if p.Auth != nil {
		next.Auth = *p.Auth
	}
	if next.Auth == "" && next.Kind == AgentProviderAnthropic {
		next.Auth = AgentProviderAuthAPIKey
	}
	if p.CACert != nil {
		cert, err := cleanCACert("ca_cert", *p.CACert)
		if err != nil {
			return err
		}
		next.CACert = cert
	}
	if p.Secret != nil {
		next.Secret = *p.Secret
	}
	// The same key counts as new: the account behind it may work again.
	if p.Secret != nil || next.BaseURL != a.BaseURL || next.Auth != a.Auth || next.CACert != a.CACert {
		next.Generation++
		next.Status = AgentProviderReady
	}
	if err := next.validate(); err != nil {
		return err
	}
	*a = next
	return nil
}

func (a *AgentProvider) validate() error {
	if err := a.Kind.Validate(); err != nil {
		return err
	}
	if err := checkSetting("name", a.Name, maxProviderName); err != nil {
		return err
	}
	if strings.HasPrefix(a.Name, AgentProviderIDPrefix) {
		return fmt.Errorf("%w: name must not start with %s", ErrValidation, AgentProviderIDPrefix)
	}
	if err := ValidateAgentModel(a.Model); err != nil {
		return err
	}
	if a.BaseURL != "" {
		if err := checkProviderURL(a.BaseURL); err != nil {
			return err
		}
	} else if a.Kind == AgentProviderOpenAICompatible {
		return fmt.Errorf("%w: base_url is required for %s", ErrValidation, a.Kind)
	}
	if a.Kind != AgentProviderAnthropic {
		if a.Auth != "" {
			return fmt.Errorf("%w: auth can only be set for %s", ErrValidation, AgentProviderAnthropic)
		}
	} else if a.Auth != AgentProviderAuthAPIKey && a.Auth != AgentProviderAuthBearer {
		return fmt.Errorf("%w: auth must be %s or %s", ErrValidation, AgentProviderAuthAPIKey, AgentProviderAuthBearer)
	}
	if a.Secret == "" && a.Kind == AgentProviderAnthropic && a.usesAnthropicAPI() {
		return fmt.Errorf("%w: secret is required for %s without a custom base_url", ErrValidation, a.Kind)
	}
	return checkAPIKey(a.Secret.Reveal())
}

// usesAnthropicAPI reports whether a valid BaseURL means Anthropic's own API.
func (a *AgentProvider) usesAnthropicAPI() bool {
	if a.BaseURL == "" {
		return true
	}
	u, err := url.Parse(a.BaseURL)
	return err != nil || strings.EqualFold(u.Hostname(), anthropicHost)
}

// ValidateAgentModel checks a model name.
func ValidateAgentModel(model string) error { return checkSetting("model", model, maxProviderModel) }

// checkSetting requires one line of printable text.
func checkSetting(field, v string, maxLen int) error {
	switch {
	case v == "":
		return fmt.Errorf("%w: %s is required", ErrValidation, field)
	case len(v) > maxLen:
		return fmt.Errorf("%w: %s must not be longer than %d bytes", ErrValidation, field, maxLen)
	case strings.TrimSpace(v) != v, strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }):
		return fmt.Errorf("%w: %s must be one line of printable characters without surrounding spaces", ErrValidation, field)
	}
	return nil
}

func checkAPIKey(key string) error {
	// Claude subscription sign-ins are refused whatever the provider.
	if strings.Contains(key, "sk-ant-oat") || strings.Contains(key, "claudeAiOauth") {
		return fmt.Errorf("%w: secret is a Claude subscription sign-in, which is not supported; use an API key", ErrValidation)
	}
	if strings.TrimSpace(key) != key || strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' }) {
		return fmt.Errorf("%w: secret must be one line of printable characters without surrounding spaces", ErrValidation)
	}
	return nil
}

func checkProviderURL(raw string) error {
	if err := checkSetting("base_url", raw, maxProviderBaseURL); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%w: base_url must be an http(s) URL with a host", ErrValidation)
	}
	if u.User != nil {
		return fmt.Errorf("%w: base_url must not contain a user name or password", ErrValidation)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("%w: base_url must not contain a query or fragment", ErrValidation)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w: base_url has an invalid port", ErrValidation)
		}
	}
	return nil
}

// cleanCACert returns only the certificates of a PEM bundle, and refuses
// anything else in it, such as a private key.
func cleanCACert(field, bundle string) (string, error) {
	invalid := fmt.Errorf("%w: %s must contain only PEM certificates", ErrValidation, field)
	rest := []byte(strings.TrimSpace(bundle))
	var out strings.Builder
	blocks := 0
	for len(rest) > 0 {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil || block.Type != "CERTIFICATE" {
			return "", invalid
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return "", invalid
		}
		blocks++
		out.Write(pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes}))
		rest = []byte(strings.TrimSpace(string(rest)))
	}
	if blocks != strings.Count(bundle, "-----BEGIN ") {
		return "", invalid // Decode skips damaged blocks
	}
	return out.String(), nil
}
