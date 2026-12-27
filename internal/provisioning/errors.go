// SPDX-License-Identifier: Apache-2.0

// Package provisioning sets up projects across the services
// (workfort.flow.v1/project_provisioning.proto).
package provisioning

import (
	"errors"
	"fmt"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"
)

// Error is a refusal with one of the codes the services share. Its message is
// safe to show.
type Error struct {
	Code           commonv1.ProvisioningErrorCode
	Message        string
	OperationID    string
	CurrentHeadSHA string
}

// Errorf returns an *Error.
func Errorf(code commonv1.ProvisioningErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string { return e.Code.String() + ": " + e.Message }

// Proto returns the wire form of e.
func (e *Error) Proto() *commonv1.ProvisioningError {
	return &commonv1.ProvisioningError{Code: e.Code, Message: e.Message, OperationId: e.OperationID, CurrentHeadSha: e.CurrentHeadSHA}
}

// FromProto returns p as an error, or nil without a code.
func FromProto(p *commonv1.ProvisioningError) *Error {
	if p.GetCode() == commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNSPECIFIED {
		return nil
	}
	return &Error{Code: p.GetCode(), Message: p.GetMessage(), OperationID: p.GetOperationId(), CurrentHeadSHA: p.GetCurrentHeadSha()}
}

// CodeOf returns the code of the *Error in err, or UNSPECIFIED.
func CodeOf(err error) commonv1.ProvisioningErrorCode {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNSPECIFIED
}

// HTTPStatus is the documented status of a code.
func HTTPStatus(code commonv1.ProvisioningErrorCode) int {
	switch code {
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT:
		return http.StatusBadRequest
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED,
		commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED,
		commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING:
		return http.StatusForbidden
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_SOURCE_NOT_PUBLIC,
		commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IMPORT_REF_INVALID,
		commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED,
		commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED:
		return http.StatusUnprocessableEntity
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE:
		return http.StatusServiceUnavailable
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNSPECIFIED:
		return http.StatusInternalServerError
	}
	return http.StatusConflict
}

// MaxKeyLength is the most characters of an idempotency key.
const MaxKeyLength = 128

// ValidKey reports whether key can be an idempotency key.
func ValidKey(key string) bool { return key != "" && len([]rune(key)) <= MaxKeyLength }

// Fingerprint returns the hash of a normalized request. Clear the key and any
// secret first.
func Fingerprint(m proto.Message) (string, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		return "", err
	}
	return digest([]byte(m.ProtoReflect().Descriptor().FullName()), b), nil
}
