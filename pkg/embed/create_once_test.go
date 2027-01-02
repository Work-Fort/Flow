// SPDX-License-Identifier: Apache-2.0
package embed_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/media/s3test"
)

// TestCreateWorkItemIdempotency repeats creates with an idempotency key, with an
// embedded Flow and a daemon, on both databases.
func TestCreateWorkItemIdempotency(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name  string
		start func(*testing.T, string, *s3test.Bucket) *uploadFlow
	}{{"Embedded", startEmbedded}, {"Connected", startConnected}} {
		for _, backend := range []string{"SQLite", "Postgres"} {
			t.Run(mode.name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				dsn := filepath.Join(t.TempDir(), "flow.db")
				if backend == "Postgres" {
					dsn = newDatabase(t)
				}
				createOnceContract(t, mode.start(t, dsn, s3test.New(t)))
			})
		}
	}
}

func createOnceContract(t *testing.T, f *uploadFlow) {
	instance := func(name string) string {
		return f.create(t, "/v1/instances", map[string]any{"template_id": "dual-forge-sdlc", "team_id": "team", "name": name, "key": name})
	}
	one, two := instance("one"), instance("two")
	post := func(instance, key string, req *flowv1.CreateWorkItemRequest) (int, string, string) {
		t.Helper()
		body, err := wire.Marshal(req)
		if err != nil {
			t.Error(err)
		}
		status, raw := f.call(t, http.MethodPost, "/v1/instances/"+instance+"/items", key, body)
		var out struct{ ID string }
		_ = json.Unmarshal([]byte(raw), &out)
		return status, out.ID, raw
	}
	created := func(instance, key string, req *flowv1.CreateWorkItemRequest) string {
		t.Helper()
		status, id, raw := post(instance, key, req)
		if status != http.StatusCreated || id == "" {
			t.Fatalf("create = %d: %s", status, raw)
		}
		return id
	}
	wantItems := func(instance string, want int) {
		t.Helper()
		var items []struct{ ID string }
		_, raw := f.call(t, http.MethodGet, "/v1/instances/"+instance+"/items", f.admin, nil)
		if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) != want {
			t.Errorf("%s has %d items (%v), want %d", instance, len(items), err, want)
		}
	}
	request := func() *flowv1.CreateWorkItemRequest {
		fields, err := structpb.NewStruct(map[string]any{"caller": "unverified", "n": 1})
		if err != nil {
			t.Fatal(err)
		}
		return &flowv1.CreateWorkItemRequest{Title: "Call back", Description: "About a bill", Tags: []string{"billing"}, Fields: fields, IdempotencyKey: "call-1"}
	}

	first := created(one, f.writer, request())
	repeat := func(where, instance string) {
		t.Helper()
		if status, id, raw := post(instance, f.writer, request()); status != http.StatusOK || id != first {
			t.Errorf("repeat %s = %d, %s, want 200 and %s: %s", where, status, id, first, raw)
		}
	}
	repeat("at once", one)
	repeat("by the instance's key", "one")
	// A retry finds its item also when that has changed since.
	if status, raw := f.call(t, http.MethodPatch, "/v1/items/"+first, f.admin, map[string]any{"title": "Called back", "priority": "high"}); status != http.StatusOK {
		t.Fatalf("patch = %d: %s", status, raw)
	}
	repeat("after an edit", one)

	changed := request()
	changed.Description = "About something else"
	status, id, raw := post(one, f.writer, changed)
	if status != http.StatusConflict || id != "" || strings.Contains(raw, first) {
		t.Errorf("changed request = %d: %s", status, raw)
	}
	if _, raw := f.call(t, http.MethodGet, "/v1/items/"+first, f.admin, nil); !strings.Contains(raw, "Called back") || !strings.Contains(raw, "About a bill") {
		t.Errorf("the item changed: %s", raw)
	}
	wantItems(one, 1)

	// Others with the same key get items of their own, whatever they ask for.
	if id := created(one, f.worker, request()); id == first {
		t.Error("another caller got the item")
	}
	if id := created(one, f.admin, changed); id == first {
		t.Error("another caller got the item")
	}
	if id := created(two, f.writer, request()); id == first {
		t.Error("another instance got the item")
	}
	if status, _, raw := post(one, f.reader, request()); status != http.StatusForbidden {
		t.Errorf("a caller that may not create = %d: %s", status, raw)
	}
	wantItems(one, 3)
	wantItems(two, 1)

	for _, bad := range []string{strings.Repeat("k", 129), "a\nb", "\u0000"} {
		req := request()
		req.IdempotencyKey = bad
		if status, _, raw := post(two, f.writer, req); status != http.StatusBadRequest {
			t.Errorf("key %q = %d: %s", bad, status, raw)
		}
	}
	// A refused create doesn't use up its key.
	req := request()
	req.IdempotencyKey, req.DependsOn = strings.Repeat("k", 128), []string{"wi_missing"}
	if status, _, raw := post(two, f.admin, req); status != http.StatusUnprocessableEntity {
		t.Errorf("missing dependency = %d: %s", status, raw)
	}
	req.DependsOn = nil
	created(two, f.admin, req)
	// Without a key, every request creates an item.
	req.IdempotencyKey = ""
	if created(two, f.writer, req) == created(two, f.writer, req) {
		t.Error("two creates without a key gave one item")
	}
	wantItems(two, 4)

	race := request()
	race.IdempotencyKey = "race"
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids, statuses := map[string]int{}, map[int]int{}
	for range 10 {
		wg.Go(func() {
			status, id, _ := post(two, f.writer, race)
			mu.Lock()
			defer mu.Unlock()
			ids[id]++
			statuses[status]++
		})
	}
	wg.Wait()
	if len(ids) != 1 || ids[""] != 0 || statuses[http.StatusCreated] != 1 || statuses[http.StatusOK] != 9 {
		t.Errorf("concurrent creates gave items %v with statuses %v", ids, statuses)
	}
	wantItems(two, 5)
}
