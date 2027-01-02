// SPDX-License-Identifier: Apache-2.0

// Package bundle reads, checks and writes portable workflows, the
// workfort.flow.v1.WorkflowBundle files that catalogs publish. workflow_bundle.proto
// has the rules; what this package refuses, it never repairs.
package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/jcs"
)

// Limits of a bundle's bytes.
const (
	MaxBytes = 512 << 10
	maxDepth = 16
)

// Problem is one thing that is wrong with a bundle.
type Problem struct {
	// Location is where, such as "steps[1].key". Empty: the file itself.
	Location string
	Message  string
}

func (p Problem) Error() string {
	if p.Location == "" {
		return p.Message
	}
	return p.Location + ": " + p.Message
}

// Digest returns "sha256:<hex>" of raw.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ValidDigest reports whether s is written as Digest writes it.
func ValidDigest(s string) bool {
	hexPart, ok := bytes.CutPrefix([]byte(s), []byte("sha256:"))
	return ok && len(hexPart) == 64 && !slices.ContainsFunc(hexPart, func(c byte) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	})
}

// Encode writes b in the one form that a bundle has.
func Encode(b *flowv1.WorkflowBundle) ([]byte, error) {
	raw, err := wire.Marshal(b)
	if err != nil {
		return nil, err
	}
	return jcs.Transform(raw)
}

// Decode reads a bundle. It refuses every file that Encode wouldn't write: an
// archive, unknown or repeated keys, and another way to write the same content. It
// doesn't check the content, see Checker.
func Decode(raw []byte) (*flowv1.WorkflowBundle, error) {
	switch {
	case len(raw) > MaxBytes:
		return nil, Problem{Message: fmt.Sprintf("the workflow is larger than %d bytes", MaxBytes)}
	case len(raw) == 0 || raw[0] != '{':
		return nil, Problem{Message: "the workflow is not a JSON object; archives and other files are refused"}
	case nesting(raw) > maxDepth:
		return nil, Problem{Message: fmt.Sprintf("the workflow nests more than %d deep", maxDepth)}
	}
	var b flowv1.WorkflowBundle
	if err := protojson.Unmarshal(raw, &b); err != nil { // refuses unknown and repeated keys
		return nil, Problem{Message: "the workflow is not in the portable format: " + err.Error()}
	}
	again, err := Encode(&b)
	if err != nil {
		return nil, Problem{Message: "the workflow can't be written again: " + err.Error()}
	}
	if !bytes.Equal(again, raw) {
		return nil, Problem{Message: "the workflow is not written in its one canonical form (RFC 8785)"}
	}
	return &b, nil
}

// nesting returns how deep the arrays and objects in raw nest. It stops past
// maxDepth, so nothing recurses over a hostile file.
func nesting(raw []byte) int {
	depth, deepest, text := 0, 0, false
	for i := 0; i < len(raw) && deepest <= maxDepth; i++ {
		switch c := raw[i]; {
		case text && c == '\\':
			i++
		case c == '"':
			text = !text
		case text:
		case c == '{' || c == '[':
			depth++
			deepest = max(deepest, depth)
		case c == '}' || c == ']':
			depth--
		}
	}
	return deepest
}

// Members of an entry that its digest covers (catalog.proto, entry_digest).
var (
	entryMembers = []string{
		"id", "name", "label", "version", "tagline", "description", "category", "author", "license", "repo_url",
		"docs_url", "tags", "min_flow_version", "bundle_digest", "bundle_size_bytes", "preview_assets",
	}
	assetMembers = []string{"digest", "media_type", "alt"}
)

// DecodeEntry reads a catalog's answer about one workflow. A newer catalog may say more
// than this Flow knows, so unknown keys are dropped here: one that matters changes the
// digest.
func DecodeEntry(raw []byte) (*armoryv1.CatalogWorkflow, error) {
	var r armoryv1.GetCatalogWorkflowResponse
	if err := wire.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	w := r.GetWorkflow().GetWorkflow()
	if w == nil {
		return nil, fmt.Errorf("the answer has no workflow")
	}
	return w, nil
}

// EntryDigest computes the digest of a published entry.
func EntryDigest(w *armoryv1.CatalogWorkflow) (string, error) {
	raw, err := protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}.Marshal(proto.Message(w))
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return "", err
	}
	for k, v := range doc {
		if list, ok := v.([]any); !slices.Contains(entryMembers, k) || ok && len(list) == 0 {
			delete(doc, k)
		}
	}
	assets, _ := doc["preview_assets"].([]any)
	for _, a := range assets {
		asset, _ := a.(map[string]any)
		for k := range asset {
			if !slices.Contains(assetMembers, k) {
				delete(asset, k)
			}
		}
	}
	canonical, err := jcs.Marshal(doc)
	if err != nil {
		return "", err
	}
	return Digest(canonical), nil
}
