// SPDX-License-Identifier: Apache-2.0

// Package requests is a sample for the check of packages in typedRequests.
package requests

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
)

// do is listed in typedRequests.
func do(body proto.Message) error {
	b, err := wire.Marshal(body)
	if err != nil {
		return err
	}
	_, err = http.NewRequest("POST", "http://service", bytes.NewReader(b))
	return err
}

// Typed sends a Proto type and makes a request without a body.
func Typed() error {
	if _, err := http.NewRequest("GET", "http://service", nil); err != nil {
		return err
	}
	return do(&combinev1.Issue{})
}

// Marshals writes a body by hand from a value whose type the scan can't see.
func Marshals(v any) ([]byte, error) { return json.Marshal(v) }

// Encodes does the same with an encoder.
func Encodes(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }

// Requests sends a body that do has not written.
func Requests(body io.Reader) error {
	_, err := http.NewRequest("POST", "http://service", body)
	return err
}

// Posts does the same without a request.
func Posts(c *http.Client, body io.Reader) error {
	resp, err := c.Post("http://service", "application/json", body)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
