// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"net"
	"net/http"
	"strconv"
	"sync"
)

// FakeCombine serves Combine's upstream event feed and CI endpoints for one
// repository.
type FakeCombine struct {
	Repo string

	mu     sync.Mutex
	events []map[string]any
	read   int64 // highest "after" requested
	checks map[string][]map[string]any
	logs   map[string]fakeJobLog
}

type fakeJobLog struct {
	status int
	body   any
}

// SetCIChecks sets the checks that the CI checks endpoint lists for a commit.
func (c *FakeCombine) SetCIChecks(sha string, checks []map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checks == nil {
		c.checks = map[string][]map[string]any{}
	}
	c.checks[sha] = checks
}

// SetJobLog sets the answer of the job log endpoint for a job.
func (c *FakeCombine) SetJobLog(jobID string, status int, body any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logs == nil {
		c.logs = map[string]fakeJobLog{}
	}
	c.logs[jobID] = fakeJobLog{status, body}
}

// Append adds an event, filling in its seq, id and upstream repo.
func (c *FakeCombine) Append(ev map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seq := int64(len(c.events) + 1)
	out := map[string]any{
		"seq": seq, "id": "github:event:" + strconv.FormatInt(seq, 10), "source": "github",
		"repo": c.Repo, "upstream_repo": "acme/" + c.Repo, "backfill": false, "head_repo": "acme/" + c.Repo,
		"recorded_at": "2026-12-15T12:00:" + strconv.Itoa(10+int(seq)) + "Z",
	}
	for k, v := range ev {
		out[k] = v
	}
	c.events = append(c.events, out)
}

// CaughtUp reports whether a reader has asked for events past the last one.
func (c *FakeCombine) CaughtUp() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read >= int64(len(c.events))
}

// Start begins serving on a random port. Returns the base URL and a stop fn.
func (c *FakeCombine) Start() (baseURL string, stop func()) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos/"+c.Repo+"/upstream/events", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		limit, lerr := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || lerr != nil || limit < 1 || limit > 500 {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.read = max(c.read, after)
		limit = min(limit, 2) // small pages, so that tests cover paging
		events := []map[string]any{}
		next := after
		for _, e := range c.events {
			if seq := e["seq"].(int64); seq > after && len(events) < limit {
				events = append(events, e)
				next = seq
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"events": events, "next_after": next, "oldest_seq": min(1, len(c.events)),
			"feed_id": "feed-1", "latest_seq": len(c.events), "has_more": next < int64(len(c.events)),
		})
	})
	mux.HandleFunc("GET /api/v1/repos/"+c.Repo+"/ci/checks", func(w http.ResponseWriter, r *http.Request) {
		sha := r.URL.Query().Get("sha")
		c.mu.Lock()
		checks, ok := c.checks[sha]
		c.mu.Unlock()
		if !ok {
			checks = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"repo": c.Repo, "upstream": "acme/" + c.Repo, "sha": sha, "checks": checks})
	})
	mux.HandleFunc("GET /api/v1/repos/"+c.Repo+"/ci/jobs/{job}/log", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		l, ok := c.logs[r.PathValue("job")]
		c.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such job"})
			return
		}
		writeJSON(w, l.status, l.body)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("fake_combine: listen: " + err.Error())
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String(), func() { srv.Close() }
}
