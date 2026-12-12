// SPDX-License-Identifier: GPL-2.0-only
package nexus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// FileConfig represents `.nexus/config.yaml` produced by the Nexus CLI.
type FileConfig struct {
	Identity string   `yaml:"identity"`
	Daemons  []string `yaml:"daemons"`
}

// ResolveCredentials resolves the Nexus HTTP endpoints and Bearer token (`nxk_...`).
// Explicit urls/url/tokenFile/explicitToken take precedence over `.nexus/` discovery
// (`configDir`, upward `.nexus/` search from CWD, then `$XDG_CONFIG_HOME/nexus`).
func ResolveCredentials(urls []string, explicitToken, tokenFile, configDir string) ([]string, string, error) {
	resolvedURLs := normalizeURLs(urls)

	var tok string
	if strings.TrimSpace(tokenFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(tokenFile))
		if err != nil {
			return nil, "", fmt.Errorf("read nexus token file %q: %w", tokenFile, err)
		}
		tok = strings.TrimSpace(string(b))
	} else if strings.TrimSpace(explicitToken) != "" {
		tok = strings.TrimSpace(explicitToken)
	}

	dir := findNexusDir(configDir)
	if dir != "" {
		cfgPath := filepath.Join(dir, "config.yaml")
		if b, err := os.ReadFile(cfgPath); err == nil {
			var fc FileConfig
			if err := yaml.Unmarshal(b, &fc); err != nil {
				return nil, "", fmt.Errorf("parse %q: %w", cfgPath, err)
			}
			// Only adopt endpoints from configDir when explicitly requested or when no CLI URLs were supplied.
			if len(resolvedURLs) == 0 && strings.TrimSpace(configDir) != "" {
				resolvedURLs = normalizeURLs(fc.Daemons)
			}
			if tok == "" && strings.TrimSpace(fc.Identity) != "" {
				idPath := filepath.Join(dir, "identities", strings.TrimSpace(fc.Identity))
				if kb, err := os.ReadFile(idPath); err == nil {
					tok = strings.TrimSpace(string(kb))
				}
			}
		} else if strings.TrimSpace(configDir) != "" {
			return nil, "", fmt.Errorf("read nexus config %q: %w", cfgPath, err)
		}
	} else if strings.TrimSpace(configDir) != "" {
		return nil, "", fmt.Errorf("nexus config dir %q not found", configDir)
	}

	return resolvedURLs, tok, nil
}

func findNexusDir(explicitDir string) string {
	if d := strings.TrimSpace(explicitDir); d != "" {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
		return ""
	}
	if wd, err := os.Getwd(); err == nil {
		cur := wd
		for {
			candidate := filepath.Join(cur, ".nexus")
			if st, err := os.Stat(candidate); err == nil && st.IsDir() {
				return candidate
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		candidate := filepath.Join(xdg, "nexus")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	} else if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".config", "nexus")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	}
	return ""
}

func normalizeURLs(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			u := strings.TrimRight(strings.TrimSpace(part), "/")
			if u == "" {
				continue
			}
			if _, ok := seen[u]; ok {
				continue
			}
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	return out
}
