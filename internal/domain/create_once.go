// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxIdempotencyKeyBytes is how long an idempotency key may be.
const MaxIdempotencyKeyBytes = 128

// ErrIdempotencyConflict means that the caller already used the idempotency key
// in this instance, for another request. Nothing was created.
var ErrIdempotencyConflict = errors.New("idempotency_key was already used for a different request")

// CreateOnce makes creating a work item safe to repeat: in an instance, a
// principal's key creates at most one item.
type CreateOnce struct {
	// Principal is the authenticated caller (see PreferencePrincipal), or
	// empty when Flow runs without authentication.
	Principal string
	Key       string
	// RequestHash is the NewWorkItemRequest.Hash of the request.
	RequestHash string
}

// Match compares the hash stored for o's key with o's own: nil when the request
// is the same, else ErrIdempotencyConflict.
func (o *CreateOnce) Match(storedHash string) error {
	if storedHash != o.RequestHash {
		return ErrIdempotencyConflict
	}
	return nil
}

// AlreadyCreatedError means that the same request with the same key already
// created WorkItemID, so that nothing was created now.
type AlreadyCreatedError struct{ WorkItemID string }

func (e *AlreadyCreatedError) Error() string {
	return fmt.Sprintf("work item %q was already created with this idempotency_key", e.WorkItemID)
}

// Is makes it an ErrAlreadyExists.
func (e *AlreadyCreatedError) Is(target error) bool { return target == ErrAlreadyExists }

// ValidateIdempotencyKey checks a key that is not empty.
func ValidateIdempotencyKey(key string) error {
	switch {
	case len(key) > MaxIdempotencyKeyBytes:
		return fmt.Errorf("%w: idempotency_key is %d bytes long, at most %d are allowed", ErrValidation, len(key), MaxIdempotencyKeyBytes)
	case !utf8.ValidString(key):
		return fmt.Errorf("%w: idempotency_key is not valid UTF-8", ErrValidation)
	case strings.ContainsFunc(key, func(r rune) bool { return !unicode.IsPrint(r) }):
		return fmt.Errorf("%w: idempotency_key must have printable characters only", ErrValidation)
	}
	return nil
}

// NewWorkItemRequest is what a client asked for when it created a work item,
// without its idempotency key and without anything Flow adds.
type NewWorkItemRequest struct {
	Title           string          `json:"title"`
	Description     string          `json:"description"`
	AssignedAgentID string          `json:"assigned_agent_id"`
	Priority        Priority        `json:"priority"`
	Fields          json.RawMessage `json:"fields"`
	MilestoneID     string          `json:"milestone_id"`
	Bucket          Bucket          `json:"bucket"`
	Rank            *int64          `json:"rank"`
	BeforeItemID    string          `json:"before_item_id"`
	AfterItemID     string          `json:"after_item_id"`
	Tags            []string        `json:"tags"`
	DependsOn       []string        `json:"depends_on"`
}

// Hash returns the SHA-256 of r in a canonical form, in which requests that ask
// for the same item are equal: defaults filled in, object keys sorted, tags and
// dependencies normalized and in any order. It depends on nothing but r, so a
// request keeps its hash whatever changes in Flow. Stored hashes are compared
// with it: changing the form makes retries of earlier requests conflict.
func (r NewWorkItemRequest) Hash() (string, error) {
	fields, named, err := TakeDependsOn(r.Fields)
	if err != nil {
		return "", err
	}
	if r.Fields, err = canonicalFields(fields); err != nil {
		return "", err
	}
	r.DependsOn = SplitItemIDs(slices.Concat(r.DependsOn, named))
	slices.Sort(r.DependsOn)
	if r.Tags, err = CheckedTags(r.Tags); err != nil {
		return "", err
	}
	r.Tags = slices.Sorted(slices.Values(r.Tags))
	r.AssignedAgentID = strings.TrimSpace(r.AssignedAgentID)
	if r.Priority == "" {
		r.Priority = PriorityNormal
	}
	if r.Bucket == "" {
		r.Bucket = BucketBacklog
	}
	b, err := json.Marshal(r)
	if err != nil {
		return "", fmt.Errorf("hash work item request: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// canonicalFields sorts the keys of fields and keeps its numbers as written.
// No fields, null and {} are the same.
func canonicalFields(fields json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(fields)) == 0 {
		return json.RawMessage("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(fields))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: fields: %v", ErrValidation, err)
	}
	if v == nil {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(v)
}
