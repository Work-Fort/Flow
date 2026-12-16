// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAgentNetworkClean(t *testing.T) {
	cert := testCert(t)
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("zzsecretzz")}))
	for name, tc := range map[string]struct {
		n    AgentNetwork
		want string // error text; empty means valid
	}{
		"empty":               {AgentNetwork{}, ""},
		"all":                 {AgentNetwork{HTTPProxy: "http://u:p%40ss@proxy.corp:3128/", HTTPSProxy: "https://[fd00::1]:8443", NoProxy: "a, .b", CABundle: "# Corp\n" + cert + "\r\n" + cert}, ""},
		"no scheme":           {AgentNetwork{HTTPProxy: "zzsecretzz:3128"}, "http_proxy must be"},
		"socks":               {AgentNetwork{HTTPSProxy: "socks5://zzsecretzz:1"}, "https_proxy must be"},
		"no host":             {AgentNetwork{HTTPProxy: "http://u:zzsecretzz@"}, "http_proxy has no valid host"},
		"strange host":        {AgentNetwork{HTTPProxy: "http://zzsecretzz,x"}, "http_proxy has no valid host"},
		"port":                {AgentNetwork{HTTPProxy: "http://zzsecretzz:70000"}, "http_proxy has an invalid port"},
		"no port":             {AgentNetwork{HTTPProxy: "http://zzsecretzz:"}, "http_proxy has an invalid port"},
		"line break":          {AgentNetwork{HTTPProxy: "http://zzsecretzz\nNO_PROXY=*"}, "http_proxy must not contain line breaks"},
		"final line break":    {AgentNetwork{HTTPProxy: "http://zzsecretzz\n"}, "http_proxy must not contain line breaks"},
		"encoded line break":  {AgentNetwork{HTTPProxy: "http://u:zzsecretzz%0a@h"}, "http_proxy must not contain line breaks"},
		"unencoded slash":     {AgentNetwork{HTTPProxy: "http://u:1/zzsecretzz@h"}, "URL-encode"},
		"unencoded at":        {AgentNetwork{HTTPProxy: "http://u:zzsecretzz@x@h"}, "URL-encode"},
		"unencoded hash":      {AgentNetwork{HTTPProxy: "http://u#zzsecretzz@h"}, "URL-encode"},
		"unencoded question":  {AgentNetwork{HTTPProxy: "http://u?zzsecretzz@h"}, "URL-encode"},
		"unencoded percent":   {AgentNetwork{HTTPProxy: "http://u:zzsecretzz%@h"}, "URL-encode"},
		"long":                {AgentNetwork{HTTPProxy: Secret("http://zzsecretzz" + strings.Repeat("a", MaxNetworkProxy))}, "http_proxy must not be longer"},
		"no_proxy line break": {AgentNetwork{NoProxy: "zzsecretzz\nHTTP_PROXY=x"}, "no_proxy must not contain line breaks"},
		"bundle of nothing":   {AgentNetwork{CABundle: " \n"}, "ca_bundle contains no certificate"},
		"bundle of text":      {AgentNetwork{CABundle: "zzsecretzz"}, "ca_bundle must contain only"},
		"bundle with a key":   {AgentNetwork{CABundle: cert + key}, "ca_bundle must contain only"},
		"key first":           {AgentNetwork{CABundle: key + cert}, "ca_bundle must contain only"},
		"damaged key first":   {AgentNetwork{CABundle: "-----BEGIN PRIVATE KEY-----\nzzsecretzz\n" + cert}, "ca_bundle must contain only"},
		"damaged certificate": {AgentNetwork{CABundle: strings.Replace(cert, "\nM", "\n!", 1) + cert}, "ca_bundle must contain only"},
	} {
		t.Run(name, func(t *testing.T) {
			got := tc.n
			err := got.Clean()
			if tc.want != "" {
				if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "zzsecretzz") {
					t.Fatalf("err = %v, want %q without the value", err, tc.want)
				}
				if got != tc.n {
					t.Error("refused settings were changed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := tc.n
			if want.CABundle != "" {
				want.CABundle = cert + cert
			}
			if got != want {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
	if s := fmt.Sprintf("%v %+v", AgentNetwork{HTTPProxy: "http://zzsecretzz"}, AgentNetwork{HTTPSProxy: "http://zzsecretzz"}); strings.Contains(s, "zzsecretzz") {
		t.Error("formatting reveals a proxy")
	}
}

func TestRedactProxy(t *testing.T) {
	for in, want := range map[Secret]string{
		"": " false", "http://h:1": "http://h:1 false", "http://u:p%40@h:1": "http://h:1 true", "https://u@h": "https://h true",
	} {
		got, had := RedactProxy(in)
		if fmt.Sprint(got, " ", had) != want {
			t.Errorf("%s: %s %v, want %s", in.Reveal(), got, had, want)
		}
	}
}

func TestNoProxyList(t *testing.T) {
	const direct = "localhost,127.0.0.1,::1,host.docker.internal,host.containers.internal"
	for _, tc := range []struct {
		noProxy string
		urls    []string
		want    string
	}{
		{"", nil, direct},
		{" .corp, 10.0.0.0/8  x,localhost,", []string{"http://Flow:17200", "", "https://hive/api", "http://flow:1", "http://[fd00::2]:1", ":bad"},
			".corp,10.0.0.0/8,x,localhost,127.0.0.1,::1,host.docker.internal,host.containers.internal,flow,hive,fd00::2"},
		{"a,*", []string{"http://flow"}, "*"},
	} {
		if got := (AgentNetwork{NoProxy: tc.noProxy}).NoProxyList(tc.urls...); got != tc.want {
			t.Errorf("%q: got %s, want %s", tc.noProxy, got, tc.want)
		}
	}
}

func TestAgentNetworkChangedFields(t *testing.T) {
	n := AgentNetwork{HTTPProxy: "a", HTTPSProxy: "b", NoProxy: "c", CABundle: "d"}
	if got := n.ChangedFields(n); len(got) != 0 {
		t.Errorf("unchanged: %v", got)
	}
	if got, want := n.ChangedFields(AgentNetwork{NoProxy: "c"}), []string{"http_proxy", "https_proxy", "ca_bundle"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
