// SPDX-License-Identifier: Apache-2.0
package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

// maxSharkfinAnswer bounds the answers read from Sharkfin.
const maxSharkfinAnswer = 4 << 20

// SharkfinClient calls Sharkfin as the caller, with the caller's own sign-in.
// Flow has no part in these calls, so they can do no more than the caller may.
type SharkfinClient struct {
	baseURL    string
	httpClient *http.Client
	token      string
}

// Reaction is a Unicode emoji, or a custom emoji by its ID.
type Reaction struct {
	Emoji         string
	CustomEmojiID string
}

// NewSharkfinClient finds the caller's Sharkfin and sign-in:
//   - SHARKFIN_URL (or SHARKFIN_DAEMON), which a worker of Flow has, with the
//     SHARKFIN_* credentials
//   - otherwise, when Flow's URL is a gateway's (.../api/flow), the Sharkfin
//     behind the same gateway, with the same sign-in as Flow. Flow's API keys
//     mean nothing to Sharkfin and are never sent there.
func (o *Options) NewSharkfinClient(timeout time.Duration) (*SharkfinClient, error) {
	env := func(name string) string { return strings.TrimSpace(os.Getenv(name)) }
	token, err := sharkfinToken(env)
	if err != nil {
		return nil, err
	}
	cert, key, ca := env("SHARKFIN_CLIENT_CERT"), env("SHARKFIN_CLIENT_KEY"), env("SHARKFIN_CA_CERT")

	base := cmp.Or(env("SHARKFIN_URL"), env("SHARKFIN_DAEMON"))
	if base == "" {
		gateway, ok := strings.CutSuffix(strings.TrimRight(o.EffectiveURL(), "/"), "/api/flow")
		if !ok {
			return nil, errors.New("no Sharkfin address: set SHARKFIN_URL")
		}
		base = gateway + "/api/sharkfin"
		ca = cmp.Or(ca, o.CACert)
		if token == "" && cert == "" {
			if cert, key = o.ClientCert, o.ClientKey; cert == "" {
				if token, err = o.ReadToken(); err != nil {
					return nil, err
				}
				if strings.HasPrefix(token, flowauth.KeyPrefix) {
					token = ""
				}
			}
		}
	}
	if token == "" && cert == "" {
		return nil, errors.New("no Sharkfin sign-in: set SHARKFIN_TOKEN_FILE")
	}
	c := &SharkfinClient{token: token}
	if c.baseURL, err = sharkfinBaseURL(base, cert != ""); err != nil {
		return nil, err
	}
	if cert != "" {
		c.token = ""
		c.httpClient, err = flowauth.NewMTLSHTTPClient(cert, key, ca, timeout)
	} else {
		c.httpClient, err = flowauth.NewHTTPClient(ca, timeout)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// sharkfinToken reads the token that the Sharkfin CLI would take from the
// environment.
func sharkfinToken(env func(string) string) (string, error) {
	if path := cmp.Or(env("SHARKFIN_TOKEN_FILE"), env("SHARKFIN_CREDENTIALS_FILE")); path != "" {
		return readCredentialFile(path)
	}
	return env("SHARKFIN_TOKEN"), nil
}

// sharkfinBaseURL takes what SHARKFIN_DAEMON may be: a URL, also of the
// WebSocket, or host:port.
func sharkfinBaseURL(raw string, mtls bool) (string, error) {
	if !strings.Contains(raw, "://") {
		scheme := "http"
		if mtls {
			scheme = "https"
		}
		raw = scheme + "://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("the Sharkfin address is not a URL")
	}
	switch u.Scheme {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return "", fmt.Errorf("the Sharkfin address has the unknown scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// Reactions returns everyone's reactions to a message.
func (c *SharkfinClient) Reactions(ctx context.Context, messageID int64) (*sharkfinv1.ListReactionsResponse, error) {
	var out sharkfinv1.ListReactionsResponse
	return &out, c.do(ctx, http.MethodGet, reactionsPath(messageID), &out)
}

// AddReaction adds the caller's reaction. Adding it again changes nothing.
func (c *SharkfinClient) AddReaction(ctx context.Context, messageID int64, r Reaction) (*sharkfinv1.AddReactionResponse, error) {
	var out sharkfinv1.AddReactionResponse
	return &out, c.do(ctx, http.MethodPut, reactionsPath(messageID)+r.path(), &out)
}

// RemoveReaction takes the caller's reaction back. Doing so again changes nothing.
func (c *SharkfinClient) RemoveReaction(ctx context.Context, messageID int64, r Reaction) (*sharkfinv1.AddReactionResponse, error) {
	var out sharkfinv1.AddReactionResponse
	return &out, c.do(ctx, http.MethodDelete, reactionsPath(messageID)+r.path(), &out)
}

func reactionsPath(messageID int64) string {
	return "/api/v1/messages/" + strconv.FormatInt(messageID, 10) + "/reactions"
}

func (r Reaction) path() string {
	if r.CustomEmojiID != "" {
		return "/custom/" + url.PathEscape(r.CustomEmojiID)
	}
	return "/" + url.PathEscape(r.Emoji)
}

func (c *SharkfinClient) do(ctx context.Context, method, path string, out proto.Message) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("create Sharkfin request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sharkfin: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSharkfinAnswer))
	if err != nil {
		return fmt.Errorf("read Sharkfin answer: %w", err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("sharkfin: %w", apiErrorFrom(resp.StatusCode, body))
	}
	if err := wire.Unmarshal(body, out); err != nil {
		return fmt.Errorf("the Sharkfin answer is not a %s: %w", out.ProtoReflect().Descriptor().Name(), err)
	}
	return nil
}
