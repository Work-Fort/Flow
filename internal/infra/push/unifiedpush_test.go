// SPDX-License-Identifier: Apache-2.0
package push

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/publicnet"
)

func TestPublicAddr(t *testing.T) {
	for want, addrs := range map[bool][]string{
		true: {"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"},
		false: {
			"127.0.0.1", "127.8.8.8", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "0.0.0.0", "100.64.0.1",
			"192.0.2.1", "198.18.0.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
			"::", "::1", "fe80::1", "fe80::1%eth0", "fc00::1", "fd12::1", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
			"64:ff9b::7f00:1", "2002:7f00:1::", "2001:db8::1", "2001::1", "::127.0.0.1",
		},
	} {
		for _, a := range addrs {
			if publicnet.Public(netip.MustParseAddr(a)) != want {
				t.Errorf("Public(%s) = %v", a, !want)
			}
		}
	}
}

func TestCheckEndpoint(t *testing.T) {
	p := NewUnifiedPush()
	hosts := map[string][]string{
		"up.example.com":    {"8.8.8.8", "2606:4700:4700::1111"},
		"mixed.example.com": {"8.8.8.8", "10.0.0.1"},
		"local.example.com": {"127.0.0.1"},
	}
	p.resolve = func(_ context.Context, host string) (out []netip.Addr, err error) {
		for _, a := range hosts[host] {
			out = append(out, netip.MustParseAddr(a))
		}
		if out == nil {
			err = errors.New("lookup " + host + ": no such host")
		}
		return out, err
	}
	for _, ok := range []string{"https://up.example.com/secret-path?up=1", "https://up.example.com:8443/x", "https://8.8.8.8/x", "https://up.example.com./x"} {
		if err := p.CheckEndpoint(t.Context(), ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "nonsense", "http://up.example.com/secret-path", "https:///secret-path", "ftp://up.example.com/secret-path",
		"https://user:secret-path@up.example.com/", "https://up.example.com/#secret-path", "https://up.example.com/%zzsecret-path",
		"https://mixed.example.com/secret-path", "https://local.example.com/secret-path", "https://unknown.example.com/secret-path",
		"https://127.0.0.1/secret-path", "https://[::1]/secret-path", "https://169.254.169.254/secret-path", "https://[::ffff:10.0.0.1]/secret-path",
		"https://localhost/secret-path", "https://2130706433/secret-path",
	} {
		err := p.CheckEndpoint(t.Context(), bad)
		if !errors.Is(err, domain.ErrPushEndpointNotAllowed) || strings.Contains(err.Error(), "secret-path") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestUnifiedPushWake(t *testing.T) {
	var got *http.Request
	var body string
	status, location, hits := http.StatusCreated, "", 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		b, _ := io.ReadAll(r.Body)
		got, body = r, string(b)
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	trusting := func(p *UnifiedPush) *UnifiedPush {
		p.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
		return p
	}
	p := trusting(newUnifiedPush(func(netip.Addr) bool { return true }))
	reg := domain.PushRegistration{ID: "up_1", Transport: domain.PushTransportUnifiedPush, Target: domain.Secret(srv.URL + "/secret-path")}

	if err := p.Wake(t.Context(), reg, "k"); err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(body, " ", "") != `{"v":1,"route":"up_1"}` || got.URL.Path != "/secret-path" ||
		got.Header.Get("Urgency") != "high" || got.Header.Get("TTL") == "" || got.Header.Get("Authorization")+got.Header.Get("DPoP") != "" {
		t.Fatalf("request %s %v %s", got.URL, got.Header, body)
	}

	hits, status, location = 0, http.StatusTemporaryRedirect, srv.URL+"/elsewhere"
	if err := p.Wake(t.Context(), reg, "k"); !errors.Is(err, domain.ErrPushRejected) || hits != 1 {
		t.Fatalf("redirect: %v after %d requests", err, hits)
	}

	// The address is checked when connecting too, whatever the name was
	// resolved to before, and also with a proxy in the environment.
	t.Setenv("HTTPS_PROXY", srv.URL)
	hits = 0
	err := trusting(NewUnifiedPush()).Wake(t.Context(), reg, "k")
	if !errors.Is(err, domain.ErrPushRejected) || !errors.Is(err, domain.ErrPushEndpointNotAllowed) || hits != 0 {
		t.Fatalf("loopback: %v after %d requests", err, hits)
	}

	srv.Close()
	err = p.Wake(t.Context(), reg, "k")
	if err == nil || errors.Is(err, domain.ErrPushRejected) || strings.Contains(err.Error(), "secret-path") {
		t.Fatalf("unreachable: %v", err)
	}
}
