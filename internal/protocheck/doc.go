// SPDX-License-Identifier: Apache-2.0

// Package protocheck holds a test that fails on a new Flow route, or a new
// call from Flow to another service, whose body has no Proto type.
//
// Every call between WorkFort services has a type in Proto (its
// docs/service-calls.md). untyped.txt lists the ones Flow had without one when
// the check was added. The list only gets shorter: when the check flags new
// code, use the generated type, or add the type to Proto first. After typing a
// listed call, remove its line, or run
//
//	go test ./internal/protocheck -update
//
// and check that the diff only removes lines.
//
// In the packages of typedRequests (calls to Sharkfin) every request body
// already has a type, so a new one without it always fails: it can't be listed.
//
// A route that answers with text or a file has no JSON to type. It goes in
// nonJSONRoutes in the test, never in untyped.txt.
package protocheck
