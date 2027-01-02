// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// registerBotKeyRoutes adds the routes of bots. Flow keeps only the hash of a key and
// returns the key once. With botKeysDir it also writes each key to a file there, for
// runners that mount it.
func registerBotKeyRoutes(api huma.API, store domain.Store, botKeysDir string, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-bot",
		Method:        http.MethodPost,
		Path:          "/v1/projects/{id}/bot",
		Summary:       "Bind a bot identity to a project",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Bots"},
	}, func(ctx context.Context, input *CreateBotInput) (*BotPlaintextOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "bot:manage", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if _, err := store.GetProject(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}

		var plaintext, keyID, keyHash string
		if input.Body.BringYourOwnKey {
			plaintext = strings.TrimSpace(input.Body.APIKey)
			if plaintext == "" {
				return nil, huma.NewError(http.StatusUnprocessableEntity, "api_key is required when bring_your_own_key is true")
			}
			keyHash = flowauth.HashKey(plaintext)
			keyID = strings.TrimSpace(input.Body.APIKeyID)
			if keyID == "" {
				keyID = flowauth.KeyPrefix + keyHash[:12]
			}
		} else {
			var err error
			plaintext, keyID, keyHash, err = flowauth.GenerateKey()
			if err != nil {
				return nil, huma.NewError(http.StatusInternalServerError, "failed to generate API key: "+err.Error())
			}
		}

		b := &domain.Bot{
			ID:                  NewID("bot"),
			ProjectID:           input.ID,
			APIKeyHash:          keyHash,
			APIKeyID:            keyID,
			HiveRoleAssignments: input.Body.HiveRoleAssignments,
		}
		if b.HiveRoleAssignments == nil {
			b.HiveRoleAssignments = []string{}
		}
		if err := store.CreateBot(ctx, b); err != nil {
			return nil, mapDomainErr(err)
		}
		if botKeysDir != "" {
			if err := writeBotKeyFile(botKeysDir, b.ID, plaintext); err != nil {
				log.Warn("bot key file write failed; row committed, key recoverable via rotate",
					"bot", b.ID, "err", err)
			}
		}
		created, err := store.GetBotByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		var out BotPlaintextOutput
		out.Body.Bot = botToResponse(created)
		if !input.Body.BringYourOwnKey {
			out.Body.PlaintextAPIKey = plaintext
		}
		return &out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-bot",
		Method:      http.MethodGet,
		Path:        "/v1/projects/{id}/bot",
		Summary:     "Get the bot for a project",
		Tags:        []string{"Bots"},
	}, func(ctx context.Context, input *IDPathInput) (*BotOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "project:read", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		b, err := store.GetBotByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &BotOutput{Body: botToResponse(b)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-bot",
		Method:        http.MethodDelete,
		Path:          "/v1/projects/{id}/bot",
		Summary:       "Unbind and delete the project bot",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Bots"},
	}, func(ctx context.Context, input *IDPathInput) (*struct{}, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "bot:manage", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		b, err := store.GetBotByProject(ctx, input.ID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return nil, huma.NewError(http.StatusNotFound, err.Error())
			}
			return nil, mapDomainErr(err)
		}
		if botKeysDir != "" {
			removeBotKeyFile(botKeysDir, b.ID)
		}
		if err := store.DeleteBotByProject(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "rotate-bot-key",
		Method:        http.MethodPost,
		Path:          "/v1/projects/{id}/bot/rotate-key",
		Summary:       "Rotate the scoped API key for a project bot",
		DefaultStatus: http.StatusOK,
		Tags:          []string{"Bots"},
	}, func(ctx context.Context, input *IDPathInput) (*BotPlaintextOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "bot:manage", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		b, err := store.GetBotByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}

		plaintext, keyID, keyHash, err := flowauth.GenerateKey()
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to generate new API key: "+err.Error())
		}

		b.APIKeyHash = keyHash
		b.APIKeyID = keyID
		if err := store.UpdateBot(ctx, b); err != nil {
			return nil, mapDomainErr(err)
		}
		if botKeysDir != "" {
			if err := writeBotKeyFile(botKeysDir, b.ID, plaintext); err != nil {
				log.Warn("rotate-key: key file write failed; row updated, file stale",
					"bot", b.ID, "err", err)
			}
		}

		updated, err := store.GetBotByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		var out BotPlaintextOutput
		out.Body.Bot = botToResponse(updated)
		out.Body.PlaintextAPIKey = plaintext
		return &out, nil
	})
}
