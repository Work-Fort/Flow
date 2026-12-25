// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrSignatureRequired means a decision without a signature was refused at a
// gate that requires one.
var ErrSignatureRequired = errors.New("the decision needs a signature")

// Limits of an ApprovalSignature.
const (
	maxSignatureName      = 512
	maxSignatureStatement = 64 << 10
	maxSignatureBytes     = 16 << 10
)

// ApprovalSignature is a signature that an approver's device made over a
// decision. Flow stores and returns it unchanged. It never verifies it and
// never says that it is valid: that is up to whoever acts on the decision.
type ApprovalSignature struct {
	KeyID     string `json:"key_id"`
	Algorithm string `json:"algorithm"`
	// Statement holds the exact bytes that were signed.
	Statement []byte `json:"statement"`
	Signature []byte `json:"signature"`
}

// Validate refuses a signature that lacks a part or is too large. Nil is valid.
func (s *ApprovalSignature) Validate() error {
	switch {
	case s == nil:
		return nil
	case s.KeyID == "" || s.Algorithm == "" || len(s.Statement) == 0 || len(s.Signature) == 0:
		return fmt.Errorf("%w: signature needs key_id, algorithm, statement and signature", ErrValidation)
	case len(s.KeyID) > maxSignatureName || len(s.Algorithm) > maxSignatureName:
		return fmt.Errorf("%w: signature: key_id and algorithm are at most %d bytes", ErrValidation, maxSignatureName)
	case len(s.Statement) > maxSignatureStatement:
		return fmt.Errorf("%w: signature: statement is at most %d bytes", ErrValidation, maxSignatureStatement)
	case len(s.Signature) > maxSignatureBytes:
		return fmt.Errorf("%w: signature: signature is at most %d bytes", ErrValidation, maxSignatureBytes)
	}
	return nil
}

// EncodeApprovalSignature is the stored form of s; empty for nil.
func EncodeApprovalSignature(s *ApprovalSignature) (string, error) {
	if s == nil {
		return "", nil
	}
	b, err := json.Marshal(s)
	return string(b), err
}

// DecodeApprovalSignature is the reverse of EncodeApprovalSignature.
func DecodeApprovalSignature(text string) (*ApprovalSignature, error) {
	if text == "" {
		return nil, nil
	}
	var s ApprovalSignature
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		return nil, fmt.Errorf("decode approval signature: %w", err)
	}
	return &s, nil
}
