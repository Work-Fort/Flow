// SPDX-License-Identifier: Apache-2.0

// Package sample is a sample for the scanner's own test.
package sample

import (
	"context"
	"encoding/json"
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
)

type (
	// Client calls a service.
	Client struct{}
	raw    struct{ RawBody []byte }
	answer struct{ Body []byte }
	plain  struct{ Body struct{ Name string } }
	none   struct{}
)

func (c *Client) call(method string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = http.NewRequest(method, "http://service", nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Get reads an untyped answer.
func (c *Client) Get() error {
	var out struct{ ID string }
	return c.call("GET", nil, &out)
}

// Post sends an untyped body and reads a typed answer.
func (c *Client) Post() error {
	return c.call("POST", map[string]string{"a": "b"}, &combinev1.Issue{})
}

// Routes registers typed and untyped routes.
func Routes(api huma.API, mux *http.ServeMux) {
	op := func(id string) huma.Operation { return huma.Operation{OperationID: id} }
	huma.Register(api, huma.Operation{OperationID: "typed-op"}, func(_ context.Context, in *raw) (*answer, error) {
		b, err := decode(in.RawBody)
		return &answer{Body: b}, err
	})
	untyped := op("untyped-op")
	huma.Register(api, untyped, func(context.Context, *plain) (*plain, error) { return nil, nil })
	huma.Register(api, op("no-body"), func(context.Context, *none) (*none, error) { return nil, nil })
	huma.Register(api, op("sample-stream"), func(context.Context, *none) (*huma.StreamResponse, error) { return nil, nil })
	huma.Register(api, op("unlisted-stream"), func(context.Context, *none) (*huma.StreamResponse, error) { return nil, nil })
	huma.Register(api, op("sample-not-a-stream"), func(context.Context, *none) (*plain, error) { return nil, nil })
	mux.HandleFunc("POST /plain", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /typed", func(w http.ResponseWriter, _ *http.Request) {
		b, _ := decode(nil)
		_, _ = w.Write(b)
	})
}

func decode(b []byte) ([]byte, error) {
	var m combinev1.Issue
	if err := wire.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return wire.Marshal(&m)
}
