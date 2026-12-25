// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// signatureFromJSON reads a flowv1.ApprovalSignature; nil when there is none.
func signatureFromJSON(raw json.RawMessage) (*domain.ApprovalSignature, error) {
	if len(raw) == 0 || domain.IsJSONNull(raw) {
		return nil, nil
	}
	var m flowv1.ApprovalSignature
	if err := wire.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%w: signature: %v", domain.ErrValidation, err)
	}
	s := &domain.ApprovalSignature{KeyID: m.GetKeyId(), Algorithm: m.GetAlgorithm(), Statement: m.GetStatement(), Signature: m.GetSignature()}
	return s, s.Validate()
}

func approvalToProto(a *domain.Approval) *flowv1.WorkItemApproval {
	out := &flowv1.WorkItemApproval{
		Id: a.ID, WorkItemId: a.WorkItemID, StepId: a.StepID, AgentId: a.AgentID, OnBehalfOf: a.OnBehalfOf,
		Decision: string(a.Decision), Comment: a.Comment, Timestamp: timestamppb.New(a.Timestamp),
		ApproverKind: a.ApproverKind, ApproverPrincipal: a.ApproverPrincipal, SubjectDigest: a.SubjectDigest,
	}
	if s := a.Signature; s != nil {
		out.Signature = &flowv1.ApprovalSignature{KeyId: s.KeyID, Algorithm: s.Algorithm, Statement: s.Statement, Signature: s.Signature}
	}
	return out
}

// approvalsJSON is the bare array that GET /v1/items/{id}/approvals answers.
func approvalsJSON(list []*domain.Approval) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, a := range list {
		raw, err := wire.Marshal(approvalToProto(a))
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(raw)
	}
	b.WriteByte(']')
	return b.Bytes(), nil
}
