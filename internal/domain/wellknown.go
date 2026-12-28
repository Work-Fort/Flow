// SPDX-License-Identifier: Apache-2.0
package domain

const (
	// SharkfinWebhookPath is the path of Flow's receiver for Sharkfin webhooks.
	SharkfinWebhookPath = "/v1/webhooks/sharkfin"

	// GateKindBundleRelease is the GateSubjectConfig.Kind of a gate that puts
	// one build of a web bundle live on a channel.
	GateKindBundleRelease = "web-bundle-release"
)
