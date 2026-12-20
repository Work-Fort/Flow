// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// Reasons of a ModelIssue.
const (
	// ModelIssueUnavailable: the model is gone from the provider's list.
	ModelIssueUnavailable = "unavailable"
	// ModelIssueHidden: an admin hid the model.
	ModelIssueHidden = "hidden"
)

// ModelIssue is one model that agents or teams use and that an account no
// longer offers (Hive's GET /v1/model-issues). ID is stable while the issue
// lasts, whoever is affected; if the model comes back and is dropped again,
// the new issue has a new ID. Every text in it comes from Hive and is untrusted.
type ModelIssue struct {
	ID          string           `json:"id"`
	Account     string           `json:"account"`
	Model       string           `json:"model"`
	DisplayName string           `json:"display_name"`
	Reason      string           `json:"reason"`
	Since       time.Time        `json:"since"`
	Teams       []ModelIssueTeam `json:"teams"`
	// Agents chose the model themselves; agents that get it from their team
	// are only counted in Teams[].InheritingAgents.
	Agents []ModelIssueAgent `json:"agents"`
	// URL is Hive's page of the issue; empty when Hive doesn't say.
	URL string `json:"url"`
}

// ModelIssueTeam is a team whose agents use the model.
type ModelIssueTeam struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	InheritingAgents int    `json:"inheriting_agents"`
}

// ModelIssueAgent is an agent that chose the model itself.
type ModelIssueAgent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	TeamID string `json:"team_id"`
}

// ModelIssueSource lists the open model issues. An error means the list is
// unknown: it never stands for "no issues".
type ModelIssueSource interface {
	ListModelIssues(ctx context.Context) ([]ModelIssue, error)
}
