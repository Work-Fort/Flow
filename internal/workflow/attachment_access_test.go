// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Every way to copy a chat attachment asks first whether the person may read it.
// Without a clear yes nothing is downloaded, uploaded or stored.
func TestChatAttachmentCopies_CheckThePerson(t *testing.T) {
	ctx := context.Background()
	entries := map[string]func(f *gateCardFixture, item, id string, p domain.TokenPerson) error{
		"work item": func(f *gateCardFixture, item, id string, p domain.TokenPerson) error {
			_, err := f.svc.AttachSharkfinAttachment(ctx, item, id, "kaz", p)
			return err
		},
		"gate card": func(f *gateCardFixture, item, id string, p domain.TokenPerson) error {
			_, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: item, AttachmentIDs: []string{"att_ok", id}, Actor: "kaz", Person: p})
			return err
		},
		"gate card option": func(f *gateCardFixture, item, id string, p domain.TokenPerson) error {
			_, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: item, AttachmentIDs: []string{"att_ok"}, Actor: "kaz", Person: p,
				Options: []domain.GateCardOption{{Label: "Go", Action: domain.GateCardApprove, AttachmentID: id}}})
			return err
		},
	}
	canRead := func(id string) (bool, error) {
		switch id {
		case "att_ok":
			return true, nil
		case "att_down":
			return true, errors.New("secret.png in #hidden: HTTP 503") // a yes with an error is no yes
		}
		return false, nil
	}
	for entry, copyIt := range entries {
		denied := ""
		for _, tc := range []struct {
			name, id string
			person   domain.TokenPerson
			want     error
		}{
			{"allowed", "att_ok", testPerson, nil},
			{"spaces around the ID", " att_ok ", testPerson, nil},
			{"hidden", "att_hidden", testPerson, domain.ErrPermissionDenied},
			{"removed", "att_removed", testPerson, domain.ErrPermissionDenied},
			{"malformed", "../att_ok", testPerson, domain.ErrPermissionDenied},
			{"dots", "..", testPerson, domain.ErrPermissionDenied},
			{"unavailable", "att_down", testPerson, domain.ErrAttachmentAccessUnknown},
			{"nobody", "att_ok", domain.TokenPerson{}, domain.ErrPermissionDenied},
			{"no issuer", "att_ok", domain.TokenPerson{Subject: "1001"}, domain.ErrPermissionDenied},
			{"no subject", "att_ok", domain.TokenPerson{Issuer: testPerson.Issuer}, domain.ErrPermissionDenied},
			{"same subject of another issuer", "att_ok", domain.TokenPerson{Issuer: "https://other.example.org", Subject: "1001"}, domain.ErrPermissionDenied},
		} {
			t.Run(entry+"/"+tc.name, func(t *testing.T) {
				f := newGateCardFixture(t)
				withTestMedia(t, f.svc, 1<<20)
				f.chat.canRead = canRead
				w := f.item(t, "wi_1", "")
				err := copyIt(f, w.ID, tc.id, tc.person)
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
				if tc.want == nil {
					if len(f.chat.downloads) == 0 || slices.ContainsFunc(f.chat.downloads, func(id string) bool { return id != "att_ok" }) {
						t.Fatalf("downloads = %v", f.chat.downloads)
					}
					return
				}
				atts, lerr := f.svc.ListAttachments(ctx, w.ID)
				if lerr != nil || len(atts)+len(f.chat.downloads)+len(f.chat.uploads)+len(f.chat.questions) != 0 {
					t.Fatalf("attachments = %v (%v), chat = %+v", atts, lerr, f.chat)
				}
				for _, s := range []string{"secret", "#hidden", "503"} {
					if strings.Contains(err.Error(), s) {
						t.Errorf("error tells %q: %v", s, err)
					}
				}
				// Nothing tells a hidden attachment from a removed or malformed one.
				if tc.person == testPerson && errors.Is(tc.want, domain.ErrPermissionDenied) {
					if denied == "" {
						denied = err.Error()
					}
					if err.Error() != denied {
						t.Errorf("error = %q, others get %q", err, denied)
					}
				}
			})
		}
	}
}

// Access that ends while a card's files are copied stops the next copy.
func TestCreateGateCard_AccessEndsWhileCopying(t *testing.T) {
	f := newGateCardFixture(t)
	asked := map[string]int{}
	f.chat.canRead = func(id string) (bool, error) {
		asked[id]++
		return id == "att_a" || asked[id] == 1, nil
	}
	w := f.item(t, "wi_1", "")
	_, err := f.svc.CreateGateCard(context.Background(), CreateGateCardRequest{WorkItemID: w.ID, AttachmentIDs: []string{"att_a", "att_b"}, Person: testPerson})
	if !errors.Is(err, domain.ErrPermissionDenied) || !slices.Equal(f.chat.downloads, []string{"att_a"}) || len(f.chat.questions) != 0 {
		t.Fatalf("err = %v, chat = %+v", err, f.chat)
	}
}

// uncheckedChat can download, but can't tell what others may read.
type uncheckedChat struct {
	recordingChat
	domain.ChatAttachmentDownloader
}

func TestAttachSharkfinAttachment_ProviderWithoutCheck(t *testing.T) {
	f := newGateCardFixture(t)
	withTestMedia(t, f.svc, 1<<20)
	w := f.item(t, "wi_1", "")
	f.svc.WithChat(&uncheckedChat{ChatAttachmentDownloader: f.chat})
	if _, err := f.svc.AttachSharkfinAttachment(context.Background(), w.ID, "att_ok", "kaz", testPerson); !errors.Is(err, domain.ErrInvalidState) || len(f.chat.downloads) != 0 {
		t.Fatalf("err = %v, downloads = %v", err, f.chat.downloads)
	}
}
