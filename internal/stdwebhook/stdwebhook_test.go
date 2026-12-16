// SPDX-License-Identifier: Apache-2.0
package stdwebhook

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// The example of the Standard Webhooks specification.
const (
	specSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	specID     = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	specTS     = 1614265330
	specBody   = `{"test": 2432232314}`
	specSig    = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func headers(id string, ts int64, sig string) http.Header {
	h := http.Header{}
	h.Set(HeaderID, id)
	h.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	h.Set(HeaderSignature, sig)
	return h
}

func badTimestamp() http.Header {
	h := headers(specID, specTS, specSig)
	h.Set(HeaderTimestamp, "soon")
	return h
}

func TestVerify_SpecExample(t *testing.T) {
	v, err := NewVerifier(specSecret)
	if err != nil {
		t.Fatal(err)
	}
	v.Now = func() time.Time { return time.Unix(specTS+10, 0) }
	if got := v.Sign(specID, time.Unix(specTS, 0), []byte(specBody)); got != specSig {
		t.Fatalf("Sign = %s, want %s", got, specSig)
	}
	id, err := v.Verify(headers(specID, specTS, "v1,bm90IGl0 "+specSig), []byte(specBody))
	if err != nil || id != specID {
		t.Fatalf("Verify = %q, %v", id, err)
	}
}

func TestVerify_Refusals(t *testing.T) {
	v, err := NewVerifier(specSecret)
	if err != nil {
		t.Fatal(err)
	}
	v.Now = func() time.Time { return time.Unix(specTS, 0) }
	cases := map[string]struct {
		h    http.Header
		body string
		want error
	}{
		"body changed":     {headers(specID, specTS, specSig), `{"test": 1}`, ErrSignature},
		"id changed":       {headers("msg_other", specTS, specSig), specBody, ErrSignature},
		"v2 only":          {headers(specID, specTS, "v2,"+specSig[3:]), specBody, ErrSignature},
		"too old":          {headers(specID, specTS-int64(DefaultTolerance.Seconds())-1, specSig), specBody, ErrBadTimestamp},
		"too new":          {headers(specID, specTS+int64(DefaultTolerance.Seconds())+1, specSig), specBody, ErrBadTimestamp},
		"no signature":     {headers(specID, specTS, ""), specBody, ErrMissingHeaders},
		"bad timestamp":    {badTimestamp(), specBody, ErrBadTimestamp},
		"garbage sig list": {headers(specID, specTS, "v1 v1,%%%"), specBody, ErrSignature},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(c.h, []byte(c.body)); !errors.Is(err, c.want) || !errors.Is(err, ErrSignature) {
				t.Fatalf("Verify err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestNewVerifier_BadSecrets(t *testing.T) {
	for _, s := range []string{"", "whsec_", "whsec_!!!", "whsec_c2hvcnQ="} {
		if _, err := NewVerifier(s); err == nil {
			t.Errorf("NewVerifier(%q) accepted", s)
		}
	}
	if _, err := NewVerifier("MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"); err != nil {
		t.Errorf("secret without prefix: %v", err)
	}
}
