// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"strings"
	"testing"
)

func TestItemsWorkerInspect_WaitingForPerson(t *testing.T) {
	srv, tok := newBlockedTestServer(t, `{"work_item_id":"wi_1","state":"waiting_for_person","waiting_for_person":"Kaz W"}`)
	out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_1")
	if err != nil || !strings.Contains(out, "waiting_for_person") || !strings.Contains(out, "Kaz W (a person, so no worker starts)") {
		t.Fatalf("inspect = %q, %v", out, err)
	}
	if d := (workerVM{State: "waiting_for_person", WaitingPerson: "Kaz W"}).detail(); d != "assigned to Kaz W" {
		t.Errorf("detail = %q", d)
	}
}
