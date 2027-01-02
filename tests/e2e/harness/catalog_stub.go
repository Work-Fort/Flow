// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// CatalogSource is the ID of the catalog of a CatalogStub.
const CatalogSource = "cat_7f3a"

// CatalogStub is a catalog of workflows, which the Pylon stub approves. It works out the
// digests on its own, so a test doesn't check Flow against Flow. The main module has the
// same in internal/infra/catalog/catalogtest, which this one can't import.
type CatalogStub struct {
	URL string

	mu       sync.Mutex
	approved bool
	entries  map[string]map[string]any
	bundles  map[string][]byte
	// swapped are bytes to serve in place of the bundle with a digest.
	swapped map[string][]byte
	secrets []string
	// feed is the body of /advisories.json; nil answers 404.
	feed []byte
	// asked are the requests to the catalog.
	asked []string
}

// NewCatalogStub starts a catalog without workflows, which is approved.
func NewCatalogStub(t testing.TB) *CatalogStub {
	c := &CatalogStub{approved: true, entries: map[string]map[string]any{}, bundles: map[string][]byte{}, swapped: map[string][]byte{}}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	c.URL = srv.URL
	return c
}

// ContractBundle returns the bytes of a bundle of Proto's contract tests.
func ContractBundle(t testing.TB, id string) []byte {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "flow_template_import_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Bundles []struct{ ID, Canonical string }
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, b := range v.Bundles {
		if b.ID == id {
			return []byte(b.Canonical)
		}
	}
	t.Fatalf("no bundle %s", id)
	return nil
}

// EditBundle changes a bundle and writes it in its canonical form.
func EditBundle(t testing.TB, bundle []byte, change func(doc map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(bundle, &doc); err != nil {
		t.Fatal(err)
	}
	change(doc)
	return canonicalJSON(doc)
}

// canonicalJSON is RFC 8785 for what the tests use: ASCII keys and small integers.
func canonicalJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSpace(b.Bytes())
}

// sha256Digest returns "sha256:<hex>".
func sha256Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Publish publishes bundle as version of the workflow id and returns the digests of the
// entry and the bundle. A key in extra replaces the one of the entry.
func (c *CatalogStub) Publish(id, version string, bundle []byte, extra map[string]any) (entryDigest, bundleDigest string) {
	bundleDigest = sha256Digest(bundle)
	entry := map[string]any{
		"id": id, "name": id, "label": "Release approval", "version": version, "tagline": "Approve releases", "description": "Plan, review and release.",
		"category": "productivity", "author": map[string]any{"name": "Example"}, "license": "Apache-2.0", "bundle_digest": bundleDigest, "bundle_size_bytes": len(bundle),
	}
	maps.Copy(entry, extra)
	// Members that the digest doesn't cover.
	hashed := maps.Clone(entry)
	delete(hashed, "bundle_url")
	delete(hashed, "security_scan")
	entryDigest = sha256Digest(canonicalJSON(hashed))
	if entry["bundle_url"] == nil {
		entry["bundle_url"] = "/bundles/" + strings.TrimPrefix(bundleDigest, "sha256:") + ".json"
	}
	entry["entry_digest"] = entryDigest
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[id], c.bundles[bundleDigest] = entry, bundle
	return entryDigest, bundleDigest
}

// Advise publishes the advisories as the whole feed of the catalog.
func (c *CatalogStub) Advise(advisories ...map[string]any) {
	feed := canonicalJSON(map[string]any{"schema_version": 1, "generated_at": "2027-01-02T03:04:05Z", "advisories": append([]map[string]any{}, advisories...)})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.feed = feed
}

// Requests returns what the catalog, not Pylon, was asked: the method, the address, the
// size of the body and If-None-Match.
func (c *CatalogStub) Requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// Withdraw takes the workflow id back. Its bundle stays where it is.
func (c *CatalogStub) Withdraw(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}

// Approve changes whether Pylon lists the catalog.
func (c *CatalogStub) Approve(yes bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.approved = yes
}

// Swap serves other bytes at the address of the bundle with digest; nil ends it.
func (c *CatalogStub) Swap(digest string, other []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.swapped[digest] = other
}

// Credentials returns every credential that the catalog, not Pylon, was sent.
func (c *CatalogStub) Credentials() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.secrets
}

// sources is what Pylon answers.
func (c *CatalogStub) sources() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.approved {
		return nil
	}
	return []any{map[string]any{"id": CatalogSource, "name": "Armory", "url": c.URL + "/catalog.json"}}
}

// ServeHTTP answers as the catalog.
func (c *CatalogStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	for _, h := range []string{"Authorization", "Cookie", "X-Api-Key", "Proxy-Authorization"} {
		if v := r.Header.Get(h); v != "" {
			c.secrets = append(c.secrets, h+": "+v)
		}
	}
	c.asked = append(c.asked, fmt.Sprintf("%s %s %d %s", r.Method, r.URL.RequestURI(), r.ContentLength, r.Header.Get("If-None-Match")))
	if r.URL.Path == "/advisories.json" && c.feed != nil {
		etag := `"` + sha256Digest(c.feed) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(c.feed)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/v1/workflows/"); ok && c.entries[id] != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow": map[string]any{"workflow": c.entries[id]}})
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/bundles/"); ok {
		digest := "sha256:" + strings.TrimSuffix(name, ".json")
		if raw := c.swapped[digest]; raw != nil {
			_, _ = w.Write(raw)
			return
		}
		if raw := c.bundles[digest]; raw != nil {
			_, _ = w.Write(raw)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}
