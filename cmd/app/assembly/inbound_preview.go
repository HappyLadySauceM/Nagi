package assembly

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"time"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	"github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/webpage"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	accessinfra "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/infrastructure"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func buildInboundPreview(pool *db.Pool, rt *Runtime, prompts *intentapp.PromptService, memoryRepo *memoryinfra.Repo) (intent.InboundPreviewSource, intent.InboundPreview) {
	source := intentinfra.NewInboundPreviewRepo(pool, func() int {
		return rt.SettingsProvider.Settings().Messages.RetentionDays
	})
	preview := intentapp.NewInboundPreview(intentapp.InboundPreviewOptions{
		Source: source,
		Background: intentapp.IntentBackground{
			Grants: rt.Settings, Scopes: rt.Scope, Profiles: memoryRepo, Core: memoryRepo, Facts: memoryRepo,
			MemberIdentities: rt.Directory.GroupMemberIdentities, ContactNickname: rt.Directory.ContactNickname,
		},
		ReplyMemory:  memoryRepo.PreviewCoreSnapshot,
		SharedMemory: memoryRepo,
		WithGenerationDisclosure: func(ctx context.Context, disclosure intentapp.InboundGenerationDisclosure, send func() error) error {
			tuple := disclosure.Snapshot.Scope
			return settingsinfra.WithLockedIntentRead(ctx, pool, func(tx *sql.Tx, _ settingsdomain.Settings) error {
				if err := accessinfra.LockCurrentClient(ctx, tx, disclosure.Principal); err != nil {
					return err
				}
				if len(disclosure.MemoryReads) > 0 {
					if err := memoryRepo.LockDeliveryReads(ctx, tx, tuple.BotID); err != nil {
						return err
					}
					if err := scopeinfra.LockMemoryAuthorization(ctx, tx, tuple.BotID, tuple.Kind, tuple.TargetID); err != nil {
						return err
					}
				}
				if err := source.RecheckDisclosure(ctx, tx, disclosure.Snapshot, disclosure.MemorySources); err != nil {
					return err
				}
				if len(disclosure.MemoryReads) > 0 {
					task := disclosure.Snapshot.Input.Task
					allowed, err := memoryRepo.ValidateDeliveryReads(ctx, tx, memory.DeliveryScope{
						BotID: tuple.BotID, Kind: tuple.Kind, TargetID: tuple.TargetID, ConversationID: task.ConversationID,
						InboundMessageID: task.Message.RowID, AllowHistoryRead: disclosure.Snapshot.Input.Policy.AllowHistoryRead,
					}, disclosure.MemoryReads)
					if err != nil {
						return err
					}
					if !allowed {
						return access.ErrDenied
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return send()
			})
		},
		WithSemanticDisclosure: func(ctx context.Context, disclosure intentapp.InboundSemanticDisclosure, send func() error) error {
			tuple := disclosure.Snapshot.Scope
			return settingsinfra.WithLockedIntentRead(ctx, pool, func(tx *sql.Tx, settings settingsdomain.Settings) error {
				if settingsapp.CheckLockedIntentDisclosure(ctx, settings, tuple.BotID, tuple.TargetID, disclosure.Destination,
					disclosure.WithMemory, disclosure.GrantRevision) != "" {
					return access.ErrDenied
				}
				if err := source.RecheckDisclosure(ctx, tx, disclosure.Snapshot, disclosure.MemorySources); err != nil {
					return err
				}
				if err := accessinfra.LockCurrentClient(ctx, tx, disclosure.Principal); err != nil {
					return err
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return send()
			})
		},
		Models: func(ctx context.Context, tuple access.Scope) (intentapp.InboundPreviewModels, error) {
			return inboundPreviewModels(previewContext{ctx}, rt, prompts, tuple)
		},
	})
	return source, preview
}

func inboundPreviewModels(ctx context.Context, rt *Runtime, prompts *intentapp.PromptService, tuple access.Scope) (intentapp.InboundPreviewModels, error) {
	live := rt.SettingsProvider.Settings()
	botName := previewBotName(live.Role, tuple.BotID)
	out := intentapp.InboundPreviewModels{BotName: botName, CheckRole: func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if previewBotName(rt.SettingsProvider.Settings().Role, tuple.BotID) != botName {
			return access.ErrDenied
		}
		return nil
	}}
	semantic, err := rt.Settings.ResolveCurrentIntent(ctx)
	if err == nil && reviewParticipationProtocol(semantic.Profile.Protocol) {
		dest, err := settingsapp.IntentModelDestination(semantic.Profile)
		if err == nil {
			model, err := newPreviewSemantic(semantic, nil, intentinfra.NewRequestTransport())
			if err == nil {
				out.IntentModel, out.IntentProtocol, out.Destination = semantic.Profile.Model, semantic.Profile.Protocol, dest
				out.Window = func(in intentdomain.Input, turns []intent.InteractionSnapshot) (intentapp.RelationShadowInput, error) {
					if live.Context.IntentHistoryPercent == 0 {
						in.Recent = nil
					}
					in.ConversationTokens, _ = live.Context.Intent(semantic.Profile.ContextWindow, semantic.Profile.MaxOutputTokens)
					return intentapp.BudgetedWindow(in, turns, in.ConversationTokens, func(w intentapp.RelationShadowInput) int {
						cost, _ := participationCost(intentapp.GroupParticipationRequest(w), semantic.Profile.Protocol, semantic.Profile.Model)
						return cost
					})
				}
				out.Decide = func(call context.Context, request intent.GroupParticipationRequest, check intent.InboundDispatchGuard) ([]byte, access.Usage, error) {
					invocation := *model
					invocation.guard = check
					raw, usage, count, err := invocation.GroupParticipationObserved(call, request)
					return raw, access.Usage{Requests: int64(count), InputTokens: usage.InputValue(), OutputTokens: usage.OutputValue()}, inboundModelError(call, err)
				}
			}
		}
	}
	resolve := func(ctx context.Context) (models.Resolved, error) {
		return rt.Settings.ResolveLiveModel(ctx, "generation", tuple.BotID, tuple.Kind, tuple.TargetID)
	}
	generation, err := resolve(ctx)
	if err != nil || generation.Profile.Protocol != "openai" {
		return out, nil
	}
	profile := generation.Profile
	resolvePrompt := func(ctx context.Context) intentdomain.Prompt {
		variables := map[string]string{"bot_name": botName, "scope_type": tuple.Kind, "bot_id": "1", "target_id": "2", "sender_id": "2"}
		if prompts != nil {
			return prompts.ResolveFor(ctx, intentdomain.PromptIDChatReply, intentdomain.PromptKindChatReply, intentdomain.PromptProviderOpenAI, tuple.BotID, tuple.Kind, tuple.TargetID, variables)
		}
		prompt := intentdomain.BuiltinPromptFor(intentdomain.PromptKindChatReply, intentdomain.PromptProviderOpenAI)
		return intentdomain.RenderPromptVariables(prompt, variables)
	}
	prompt := resolvePrompt(ctx)
	if !inboundReplyPromptAvailable(prompt) {
		return out, nil
	}
	out.GenerationModel, out.GenerationProtocol = profile.Model, profile.Protocol
	out.CheckGenerationRoute = func(ctx context.Context) error {
		current, err := resolve(ctx)
		currentPrompt := resolvePrompt(ctx)
		if err != nil || !reflect.DeepEqual(current, generation) || !inboundReplyPromptAvailable(currentPrompt) ||
			!reflect.DeepEqual(prompt.OpenAI, currentPrompt.OpenAI) {
			return access.ErrDenied
		}
		return nil
	}
	out.Generate = func(call context.Context, input intent.InboundReplyInput, check intent.InboundDispatchGuard) (string, access.Usage, error) {
		messages := agentapp.InboundReplyMessages(previewContext{call}, input, prompt)
		if rt.Scope != nil && input.Task.ReplyPlan != nil && input.Task.ReplyPlan.Participation == intentdomain.ParticipationRequired {
			policy, err := rt.Scope.Resolve(call, tuple.BotID, scopedomain.ScopeType(tuple.Kind), tuple.TargetID)
			if err != nil {
				return "", access.Usage{}, err
			}
			agentapp.AddWebContext(call, messages, input.Task, policy.Enabled && policy.PermissionGranted("web.search"), webpage.Read)
		}
		usePlainEffort := len(input.Materials.Subjects) == 0 && (input.Participant == nil || len(input.Participant.Memories) == 0) &&
			agentapp.UsePlainReplyEffort(input.Task)
		generated, err := generatePreview(call, generation, time.Duration(live.Agent.MaxRunDurationSeconds)*time.Second, messages, usePlainEffort, check)
		usage := access.Usage{Requests: int64(generated.Call.Requests), InputTokens: generated.Call.InputTokens, OutputTokens: generated.Call.OutputTokens}
		return generated.Text, usage, inboundModelError(call, err)
	}
	return out, nil
}

func inboundModelError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, access.ErrDenied) || errors.Is(err, intent.ErrParticipationInvalidAnswer) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return access.ErrUnavailable
}

func inboundReplyPromptAvailable(prompt intentdomain.Prompt) bool {
	switch prompt.FallbackReason {
	case "prompt_store_error", "scope_supplement_error", "invalid_local_prompt", "invalid_scope_supplement", "layered_prompt_store_unavailable":
		return false
	}
	return prompt.OpenAI != nil && strings.TrimSpace(prompt.OpenAI.SystemPrompt) != ""
}

func previewBotName(role settingsdomain.Role, botID int64) string {
	if name := strings.TrimSpace(role.CallNames[botID]); name != "" {
		return name
	}
	if name := strings.TrimSpace(role.BotName); name != "" {
		return name
	}
	return "助手"
}
