// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/cmd/admin"
	"github.com/Work-Fort/Flow/internal/bot"
	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

type captureChat struct {
	domain.ChatProvider
	texts []string
	metas []json.RawMessage
}

func (c *captureChat) PostMessage(_ context.Context, _, content string, meta json.RawMessage) (int64, error) {
	c.texts = append(c.texts, content)
	c.metas = append(c.metas, meta)
	return int64(len(c.texts)), nil
}

// A push names who pushed, or the author of the commit when Combine has no
// sender, and never ends in " by " when neither is known. This also holds for
// vocabularies stored with the old built-in template.
func TestCombineWebhook_PushAuthor(t *testing.T) {
	const legacy = `Commit on {{index .Payload "branch"}}: {{index .Payload "commit_sha"}} by {{index .Payload "author"}}`
	const sha = "2222222222222222222222222222222222222222"
	const bare = "Commit on master: " + sha
	pushes := map[string]struct {
		header string
		body   []byte
		author string
	}{
		"json sender":  {"push", readSample(t, "combine/webhook_push.json"), "pusher"},
		"proto sender": {"", readSample(t, "combine/webhook_push.proto.json"), "pusher"},
		"json commit author": {"push", []byte(`{"repository":{"name":"combine"},"sender":{"username":""},"ref":"refs/heads/master","after":"` + sha + `",
			"commits":[{"id":"` + sha + `","author":{"name":"Alice"}},{"id":"1111","author":{"name":"Bob"}}]}`), "Alice"},
		"proto commit author": {"", []byte(`{"type":"repo.pushed","timestamp":"2026-12-20T10:00:00Z","data":{"repository":{"name":"combine"},"ref":"refs/heads/master","after_sha":"` + sha + `",
			"commits":[{"sha":"` + sha + `","author":{"name":"Alice"}},{"sha":"1111","author":{"name":"Bob"}}]}}`), "Alice"},
		"json none":  {"push", []byte(`{"repository":{"name":"combine"},"sender":{"username":""},"ref":"refs/heads/master","after":"` + sha + `","commits":null}`), ""},
		"proto none": {"", []byte(`{"type":"repo.pushed","timestamp":"2026-12-20T10:00:00Z","data":{"repository":{"name":"combine"},"ref":"refs/heads/master","after_sha":"` + sha + `"}}`), ""},
	}
	for _, stored := range []bool{false, true} {
		for name, p := range pushes {
			if stored {
				name += " with stored template"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				store, err := sqlite.Open("")
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				if err := admin.SeedVocabularies(ctx, store); err != nil {
					t.Fatal(err)
				}
				vocID := "voc_builtin_sdlc"
				if stored {
					vocID = "voc_stored"
					if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: vocID, Name: "stored", Events: []domain.VocabularyEvent{
						{ID: "ve_stored", VocabularyID: vocID, EventType: "commit_landed", MessageTemplate: legacy, MetadataKeys: []string{"author"}},
					}}); err != nil {
						t.Fatal(err)
					}
				}
				if err := store.CreateProject(ctx, &domain.Project{ID: "prj_c", Name: "combine", ChannelName: "#combine", VocabularyID: vocID}); err != nil {
					t.Fatal(err)
				}
				chat := &captureChat{}
				h := daemon.HandleCombineWebhook(nil, store, bot.New(store, chat))
				if code := postCombineRaw(h, p.header, p.body); code != http.StatusNoContent {
					t.Fatalf("status = %d", code)
				}
				want := bare
				if p.author != "" {
					want += " by " + p.author
				}
				if len(chat.texts) != 1 || chat.texts[0] != want {
					t.Fatalf("messages = %q, want %q", chat.texts, want)
				}
				var meta map[string]any
				if err := json.Unmarshal(chat.metas[0], &meta); err != nil {
					t.Fatal(err)
				}
				if got, _ := meta["author"].(string); got != p.author {
					t.Fatalf("metadata author = %q, want %q", got, p.author)
				}
			})
		}
	}
}
