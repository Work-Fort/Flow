// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	uiName    = "flow"
	uiLabel   = "Workflows"
	uiRoute   = "/flow"
	uiDisplay = "nav"
	// uiIcon is a symbolic key; a shell that doesn't know it shows its generic icon.
	uiIcon = "workflow"
)

// refPrefixes are the prefixes of the IDs that POST /v1/refs resolves. The shell
// asks Flow about every ID with one of them, so milestones (mst_), which that
// route doesn't resolve, are not among them.
var refPrefixes = []string{"wi_", "stp_", "trn_", "ins_"}

// registerUIRoutes mounts /ui/health and the static file server at
// /ui/* against fsys. fsys must be rooted at the Vite output dir
// (the caller passes fs.Sub(web.Dist, "dist") for the embedded
// case, or a testing fs in tests). When fsys has no remoteEntry.js,
// /ui/health returns 503 — Scope's ServiceTracker treats that as
// "service reachable, UI not built". advertiseNotifications says,
// on every request, whether to set the manifest's notification_path to Flow's notification stream (never one of
// its ws_paths: Pylon and Scope connect to it themselves). The manifest lists
// workfort.policy.v1 when Flow serves it. When authz requires a
// policy, the manifest's metadata says whether one is active, and its status is
// "degraded" while none is. pendingWakes, when set, counts the agents that wait
// to be woken, for the metadata's pending_agent_wakes.
func registerUIRoutes(mux *http.ServeMux, fsys fs.FS, version string, advertiseNotifications func() bool, authz *AuthzService, pendingWakes func(context.Context) (int, error)) {
	hasRemoteEntry := fileExists(fsys, "remoteEntry.js")
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "dev"
	}
	var uiHash string
	if hasRemoteEntry {
		uiHash = computeUIHash(fsys)
	}

	// /ui/health serves the shared workfort.common.v1.ServiceManifest as
	// snake_case ProtoJSON (wire.Marshal) so Scope and Pylon decode every
	// service with one code path. Only the policy state, the notification
	// path and the pending wakes can change after registration; without wakes to
	// count, the body is one of four.
	status, code := "unavailable", http.StatusServiceUnavailable
	if hasRemoteEntry {
		status, code = "ok", http.StatusOK
	}
	m := &commonv1.ServiceManifest{
		Name:    uiName,
		Label:   uiLabel,
		Route:   uiRoute,
		Display: uiDisplay,
		Version: &ver,
		Status:  &status,

		CommandsPath:   proto.String(commandsPath),
		EntityPrefixes: refPrefixes,
		Icon:           uiIcon,
	}
	if uiHash != "" {
		m.UiHash = &uiHash
	}
	if authz.servesPolicy() {
		m.Capabilities = []string{sharedPolicyContract}
		m.CapabilityBasePaths = map[string]string{sharedPolicyContract: sharedPolicyBasePath}
	}
	if authz != nil {
		m.Capabilities = append(m.Capabilities, delegationContract, setupGrantsContract)
	}
	// encode returns the body without and with the notification path.
	encode := func() (bodies [2][]byte) {
		for i, path := range []*string{nil, proto.String(NotificationPath)} {
			m.NotificationPath = path
			body, err := wire.Marshal(m)
			if err != nil {
				// Only reachable on a programming error (invalid UTF-8 in a
				// constant); fail loudly at startup rather than serve bad JSON.
				panic("ui/health: marshal service manifest: " + err.Error())
			}
			bodies[i] = body
		}
		return bodies
	}
	// capabilities lets clients check once what this Flow accepts; "report":
	// transitions carry a report (see TransitionWorkItemInput).
	capabilities := func() *structpb.Value {
		return structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{
			structpb.NewStringValue("report"),
		}})
	}
	policyMetadata := func(active bool) *structpb.Struct {
		return &structpb.Struct{Fields: map[string]*structpb.Value{
			"policy_required": structpb.NewBoolValue(true), "policy_active": structpb.NewBoolValue(active),
			"capabilities": capabilities(),
		}}
	}
	required := authz != nil && authz.required
	m.Metadata = &structpb.Struct{Fields: map[string]*structpb.Value{"capabilities": capabilities()}}
	if required {
		m.Metadata = policyMetadata(true)
	}
	bodies := encode()
	noPolicyBodies := bodies
	if required {
		m.Metadata = policyMetadata(false)
		if hasRemoteEntry {
			degraded := string(StatusDegraded)
			m.Status = &degraded
		}
		noPolicyBodies = encode()
	}

	mux.HandleFunc("GET /ui/health", func(w http.ResponseWriter, r *http.Request) {
		bodies := bodies
		if authz.PolicyMissing() {
			bodies = noPolicyBodies
		}
		body := bodies[0]
		if advertiseNotifications != nil && advertiseNotifications() {
			body = bodies[1]
		}
		if pendingWakes != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			n, err := pendingWakes(ctx)
			cancel()
			if err == nil { // else left out: the answer must not depend on the database
				body = withPendingWakes(body, n)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(code)
		_, _ = w.Write(body)
	})

	fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(fsys)))
	mux.Handle("/ui/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/ui/")
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		// Probe whether the file exists before delegating to the file server.
		// Unknown paths (SPA client-side routes) fall back to index.html so
		// that browser refreshes on deep-links work correctly.
		if path != "" && path != "index.html" && !strings.HasPrefix(path, "assets/") {
			if _, err := fs.Stat(fsys, path); err != nil {
				http.ServeFileFS(w, r, fsys, "index.html")
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	}))
}

// withPendingWakes adds the number of pending wakes to the metadata of an
// encoded manifest.
func withPendingWakes(body []byte, n int) []byte {
	var m commonv1.ServiceManifest
	if err := wire.Unmarshal(body, &m); err != nil {
		return body
	}
	m.Metadata.Fields["pending_agent_wakes"] = structpb.NewNumberValue(float64(n))
	out, err := wire.Marshal(&m)
	if err != nil {
		return body
	}
	return out
}

func computeUIHash(fsys fs.FS) string {
	h := sha256.New()
	hasFiles := false
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		f, oErr := fsys.Open(path)
		if oErr != nil {
			return nil
		}
		defer f.Close()
		hasFiles = true
		_, _ = io.WriteString(h, path)
		_, _ = h.Write([]byte{0})
		_, _ = io.Copy(h, f)
		_, _ = h.Write([]byte{0})
		return nil
	})
	if !hasFiles {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func fileExists(fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
