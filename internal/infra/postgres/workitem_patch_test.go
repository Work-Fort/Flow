// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkItemPatchAndUIConfig(t *testing.T) {
	storetest.RunWorkItemPatchAndUIConfig(t, openTestStore)
}

func TestWorkerSpawnQueue(t *testing.T) {
	storetest.RunWorkerSpawnQueue(t, openTestStore)
	storetest.RunKeepWorkspace(t, openTestStore)
	storetest.RunExcludedCandidates(t, openTestStore)
}

func TestWorkerLogs(t *testing.T) {
	storetest.RunWorkerLogs(t, openTestStore)
}

func TestWorkItemSearch(t *testing.T) {
	storetest.RunWorkItemSearch(t, openTestStore)
}

func TestWorkerTraces(t *testing.T) {
	storetest.RunWorkerTraces(t, openTestStore)
}

func TestExternalEdits(t *testing.T) {
	storetest.RunExternalEdits(t, openTestStore)
}

func TestHolds(t *testing.T) {
	storetest.RunHolds(t, openTestStore)
}

func TestHoldDelivery(t *testing.T) {
	storetest.RunHoldDelivery(t, openTestStore)
}

func TestWebhookOutbox(t *testing.T) {
	storetest.RunWebhookOutbox(t, openTestStore)
}
