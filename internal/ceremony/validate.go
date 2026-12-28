// SPDX-License-Identifier: Apache-2.0
package ceremony

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// token is the form of the IDs that a delivery service chooses. It leaves no room
// for text.
var token = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// malformed is answered with 400. field is one of Flow's own names, for the log.
func malformed(field string) error {
	return fmt.Errorf("%w: %s is missing or malformed", domain.ErrValidation, field)
}

// name reports whether v can name something: short, printable and without spaces
// around it.
func name(v string) bool {
	return v != "" && len(v) <= 512 && utf8.ValidString(v) && v == strings.TrimSpace(v) &&
		!strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) })
}

func checkCreate(q *flowv1.CreateCeremonyRequest) (time.Duration, error) {
	for _, f := range []struct{ field, v string }{
		{"ceremony_origin_id", q.GetCeremonyOriginId()}, {"target_node_id", q.GetTargetNodeId()}, {"recipient_id", q.GetRecipientId()},
		{"operator_issuer", q.GetOperatorIssuer()}, {"operator_subject", q.GetOperatorSubject()},
	} {
		if !name(f.v) {
			return 0, malformed(f.field)
		}
	}
	if !domain.CeremonyName.MatchString(q.GetAction()) {
		return 0, malformed("action")
	}
	if !domain.ImmutableRef(q.GetSourceRevisionDigest()) {
		return 0, malformed("source_revision_digest")
	}
	linked := []string{q.GetLinkedWorkItemId(), q.GetLinkedGateStepId(), q.GetLinkedGateRevision()}
	if slices.ContainsFunc(linked, func(v string) bool { return v != "" }) && slices.ContainsFunc(linked, func(v string) bool { return !name(v) }) {
		return 0, malformed("linked_work_item_id, linked_gate_step_id and linked_gate_revision")
	}
	if q.GetTtl() == nil {
		return DefaultTTL, nil
	}
	if q.GetTtl().CheckValid() != nil || q.GetTtl().AsDuration() < time.Second {
		return 0, malformed("ttl")
	}
	return min(q.GetTtl().AsDuration(), MaxTTL), nil
}

func checkClaim(q *flowv1.ClaimCeremonyRequest) error {
	if !token.MatchString(q.GetClaimId()) {
		return malformed("claim_id")
	}
	if q.GetCeremonyRegistrationRevision() < 1 {
		return malformed("ceremony_registration_revision")
	}
	for _, f := range []struct{ field, v string }{
		{"request_id", q.GetRequestId()}, {"subject_digest", q.GetSubjectDigest()}, {"operator_issuer", q.GetOperatorIssuer()},
		{"operator_subject", q.GetOperatorSubject()}, {"ceremony_origin_id", q.GetCeremonyOriginId()}, {"origin", q.GetOrigin()}, {"rp_id", q.GetRpId()},
	} {
		if !name(f.v) {
			return malformed(f.field)
		}
	}
	return nil
}

// checkReceipt is the table of RecordCeremonyReceiptRequest, without the state.
func checkReceipt(q *flowv1.RecordCeremonyReceiptRequest) error {
	outcome := domain.CeremonyState(q.GetOutcome())
	if !token.MatchString(q.GetIdempotencyKey()) {
		return malformed("idempotency_key")
	}
	if q.GetClaimId() != "" && !token.MatchString(q.GetClaimId()) {
		return malformed("claim_id")
	}
	if !name(q.GetRequestId()) || !name(q.GetSubjectDigest()) || !name(q.GetRecipientId()) {
		return malformed("request_id, subject_digest or recipient_id")
	}
	if (q.GetInstalledRevision() != "") != (outcome == ready) {
		return malformed("installed_revision")
	}
	var codes []domain.CeremonyErrorCode
	switch outcome {
	case ready:
		codes = []domain.CeremonyErrorCode{none}
	case unknown:
		codes = []domain.CeremonyErrorCode{errUnknown}
	case failed:
		if codes = []domain.CeremonyErrorCode{errUnready, errDelivery}; q.GetClaimId() == "" {
			codes = []domain.CeremonyErrorCode{errPRF, errCancelled, errWrongKey, errBinding, errOrigin}
		}
	default:
		return malformed("outcome")
	}
	if !slices.Contains(codes, domain.CeremonyErrorCode(q.GetErrorCode())) {
		return malformed("error_code")
	}
	return nil
}
