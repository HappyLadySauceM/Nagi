package application

import (
	"context"
	directorycontracts "github.com/HappyLadySauceM/Nagi/internal/directory/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	BackgroundVersion     = 1
	backgroundReadTimeout = 200 * time.Millisecond
)

type intentBackgroundRoles interface {
	IntentRoleBackground(context.Context, intentdomain.Input) (*intentdomain.PromptIntentContext, []intentdomain.BackgroundRoleLayer, bool)
	FrozenIntentRole(context.Context, intentdomain.Input, []intentdomain.BackgroundRoleLayer, string) (*intentdomain.PromptIntentContext, bool)
}

type IntentBackground struct {
	Topics           memorycontracts.TopicSelector
	Roles            intentBackgroundRoles
	Facts            memorycontracts.IntentFactReader
	Grants           settingscontracts.IntentMemoryDisclosure
	Scopes           scopecontracts.Authorizer
	Profiles         memorycontracts.ProfileReader
	Core             memorycontracts.IntentCoreReader
	MemberNames      func(context.Context, int64, int64, []int64) (map[int64]string, error)
	MemberIdentities func(context.Context, int64, int64, []int64) (map[int64]directorycontracts.MemberIdentity, error)
	ContactNickname  func(context.Context, int64, int64) (string, error)
}

func (b IntentBackground) CheckRoute(ctx context.Context, dest settingscontracts.IntentDestination) string {
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	if b.Grants == nil || !b.Grants.IntentMemoryRouteCurrent(ctx, dest) || ctx.Err() != nil {
		return "background_destination_changed"
	}
	return ""
}

func (b IntentBackground) canRead(ctx context.Context, task intentdomain.Task, destination settingscontracts.IntentDestination, endpoint string) bool {
	if task.Kind != "group" || task.ConversationID == "" || b.Scopes == nil || b.Grants == nil {
		return false
	}
	policy, err := scopecontracts.ResolveConversation(ctx, b.Scopes, task.BotID, task.Kind, task.TargetID)
	return err == nil && ctx.Err() == nil && policy.Enabled && policy.AllowMemoryRead && b.Grants.MayDiscloseIntentMemory(ctx, task.BotID, task.TargetID, destination, endpoint)
}

func (b IntentBackground) CheckScope(ctx context.Context, in intentdomain.Input) string {
	return b.checkScope(ctx, in, false)
}

func (b IntentBackground) checkScope(ctx context.Context, in intentdomain.Input, withMemory bool) string {
	if b.Scopes == nil {
		return "background_scope_denied"
	}
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	policy, err := scopecontracts.ResolveConversation(ctx, b.Scopes, in.Task.BotID, in.Task.Kind, in.Task.TargetID)
	if err != nil || ctx.Err() != nil || !policy.Enabled || policy.ReplyMode == "observe_only" {
		return "background_scope_denied"
	}
	if withMemory && !policy.AllowMemoryRead {
		return "background_disclosure_denied"
	}
	if in.CurrentImageDisclosure && (!policy.StoreMessages || policy.ReplyMode != "intent_based") {
		return "background_scope_denied"
	}
	if in.GroupParticipation && (!policy.StoreMessages || policy.ReplyMode != "intent_based" || in.Policy.AllowHistoryRead &&
		(!policy.AllowHistoryRead || policy.Version != in.Policy.Version || policy.TemplateVersion != in.Policy.TemplateVersion)) {
		return "background_history_denied"
	}
	if in.SemanticV3 && !policy.StoreMessages {
		return "background_history_denied"
	}
	if (in.Focus != nil || len(in.FocusCandidates) > 0) && (!policy.StoreMessages || !policy.AllowHistoryRead) {
		return "background_history_denied"
	}
	if in.Policy.AllowHistoryRead && !policy.AllowHistoryRead && (len(in.Recent) > 0 || in.GroupContext != nil && len(in.GroupContext.Messages) > 0) {
		return "background_history_denied"
	}
	// Rules-only scopes never reach the semantic call, so no background may
	// be disclosed for them.
	// 仅规则的作用域不会进入语义调用，因此不披露任何背景。
	if policy.ReplyMode == "mention_only" {
		return "background_scope_denied"
	}
	return ""
}

func (b IntentBackground) Prepare(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination) (intentdomain.SemanticBackground, *intentdomain.BackgroundEvidence, string) {
	if in.FixedBackground {
		return b.Restore(ctx, in, dest, in.FrozenBackground)
	}
	var projection intentdomain.SemanticBackground
	evidence := &intentdomain.BackgroundEvidence{Version: BackgroundVersion, Destination: dest.Fingerprint, MemoryOutcome: "not_allowed"}
	if in.Task.Kind != "group" {
		evidence.RoleHash = RoleBackgroundHash(nil)
		evidence.MemoryOutcome = "not_applicable"
		return projection, evidence, ""
	}
	if b.Roles == nil {
		return projection, nil, ""
	}
	roleCtx, cancelRole := context.WithTimeout(ctx, backgroundReadTimeout)
	role, refs, known := b.Roles.IntentRoleBackground(roleCtx, in)
	cancelRole()
	if known {
		projection.Role = role
		evidence.RoleHash = RoleBackgroundHash(role)
		evidence.RoleLayers = refs
	}
	if b.Facts != nil && in.Policy.AllowMemoryRead && in.Task.JobID > 0 {
		readCtx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
		defer cancel()
		if b.canRead(readCtx, in.Task, dest, dest.Endpoint) {
			evidence.MemoryOutcome = "no_match"
			current, topic := intentFactQueries(in)
			facts, err := b.Facts.IntentFacts(readCtx, in.Task.BotID, in.Task.TargetID, in.Task.ConversationID, current, topic, IntentFactSubjects(in.Task), nil)
			if err != nil || !b.canRead(readCtx, in.Task, dest, dest.Endpoint) {
				evidence.MemoryOutcome = "read_unavailable"
			} else {
				if len(facts) > 0 {
					evidence.MemoryOutcome = "matched"
				}
				for _, fact := range facts {
					projection.Memories = append(projection.Memories, fact.Content)
					evidence.Memories = append(evidence.Memories, IntentFactRef(fact))
				}
			}
		}
	}
	return projection, evidence, ""
}

func intentFactQueries(in intentdomain.Input) (string, string) {
	const maxRunes = 480
	bound := func(s string) string { r := []rune(s); return string(r[:min(len(r), maxRunes)]) }
	var parts []string
	// Quoted messages carry the strongest fact evidence; authorized history
	// supplies them without topic machinery.
	// 被引用消息携带最强的事实证据；授权历史直接提供，无需话题机制。
	if in.Policy.AllowHistoryRead {
		var replyID string
		for _, segment := range in.Task.Segments {
			if segment.Type == ob.SegReply {
				replyID = segment.Data["id"]
			}
		}
		if replyID != "" {
			for _, message := range in.Recent {
				if strconv.FormatInt(message.MessageID, 10) == replyID {
					parts = append(parts, bound(message.Text))
					break
				}
			}
		}
	}
	return bound(in.Task.Message.Text), strings.Join(parts, " ")
}

func IntentFactSubjects(task intentdomain.Task) []string {
	var subjects []string
	for _, segment := range task.Segments {
		if segment.Type != ob.SegAt {
			continue
		}
		id, err := strconv.ParseInt(segment.Data["qq"], 10, 64)
		if err == nil && id > 0 && id != task.BotID {
			key := strconv.FormatInt(id, 10)
			if !slices.Contains(subjects, key) {
				subjects = append(subjects, key)
			}
		}
	}
	if len(subjects) > 1 {
		return nil
	}
	if len(subjects) == 0 && task.Message.SenderID > 0 {
		text := strings.TrimSpace(task.Message.Text)
		for _, prefix := range []string{"我叫", "请叫我", "请称呼我", "我的名字是", "我的称呼是"} {
			if strings.HasPrefix(text, prefix) && len(text) > len(prefix) {
				return []string{strconv.FormatInt(task.Message.SenderID, 10)}
			}
		}
	}
	return subjects
}

func IntentFactRef(fact memorycontracts.IntentFact) intentdomain.BackgroundMemoryRef {
	return intentdomain.BackgroundMemoryRef{ID: fact.ID, SourceMessageID: fact.SourceMessageID, Digest: intentdomain.PromptTextHash(fact.UpdatedAt.UTC().Format(time.RFC3339Nano) + "\n" + fact.Content)}
}

func (b IntentBackground) Restore(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination, evidence *intentdomain.BackgroundEvidence) (intentdomain.SemanticBackground, *intentdomain.BackgroundEvidence, string) {
	var projection intentdomain.SemanticBackground
	if evidence == nil || evidence.Version != BackgroundVersion || evidence.RoleHash == "" || evidence.Destination == "" {
		return projection, nil, "background_evidence_missing"
	}
	if dest.Fingerprint != evidence.Destination {
		return projection, nil, "background_destination_changed"
	}
	if !validMemoryEvidence(in.Task.Kind, evidence) {
		return projection, nil, "background_evidence_missing"
	}
	if in.Task.Kind != "group" {
		return projection, evidence, ""
	}
	if b.Roles == nil {
		return projection, nil, "background_role_unavailable"
	}
	roleCtx, cancelRole := context.WithTimeout(ctx, backgroundReadTimeout)
	role, ok := b.Roles.FrozenIntentRole(roleCtx, in, evidence.RoleLayers, evidence.RoleHash)
	cancelRole()
	if !ok {
		return projection, nil, "background_role_unavailable"
	}
	projection.Role = role
	if len(evidence.Memories) > 0 {
		var reason string
		projection.Memories, reason = b.VerifyFacts(ctx, in.Task, dest, dest.Endpoint, evidence.Memories)
		if reason != "" {
			return intentdomain.SemanticBackground{}, nil, reason
		}
	}
	return projection, evidence, ""
}

func validMemoryEvidence(kind string, evidence *intentdomain.BackgroundEvidence) bool {
	if kind != "group" {
		return evidence.MemoryOutcome == "not_applicable" && len(evidence.Memories) == 0 && len(evidence.RoleLayers) == 0 && evidence.RoleHash == RoleBackgroundHash(nil)
	}
	switch evidence.MemoryOutcome {
	case "matched":
		return len(evidence.Memories) > 0 && len(evidence.Memories) <= 4
	case "no_match", "not_allowed", "read_unavailable", "unavailable_at_send":
		return len(evidence.Memories) == 0
	default:
		return false
	}
}

func (b IntentBackground) VerifyFacts(ctx context.Context, task intentdomain.Task, dest settingscontracts.IntentDestination, endpoint string, refs []intentdomain.BackgroundMemoryRef) ([]string, string) {
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	if !b.canRead(ctx, task, dest, endpoint) {
		return nil, "background_disclosure_denied"
	}
	if b.Facts == nil || len(refs) > 4 {
		return nil, "background_memory_unavailable"
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	facts, err := b.Facts.IntentFacts(ctx, task.BotID, task.TargetID, task.ConversationID, "", "", IntentFactSubjects(task), ids)
	if err != nil || len(facts) != len(refs) {
		return nil, "background_memory_unavailable"
	}
	byID := make(map[string]memorycontracts.IntentFact, len(facts))
	for _, fact := range facts {
		byID[fact.ID] = fact
	}
	ordered := make([]string, 0, len(refs))
	for _, ref := range refs {
		fact, ok := byID[ref.ID]
		if !ok || IntentFactRef(fact) != ref {
			return nil, "background_memory_unavailable"
		}
		ordered = append(ordered, fact.Content)
	}
	if !b.canRead(ctx, task, dest, endpoint) {
		return nil, "background_disclosure_denied"
	}
	return ordered, ""
}

func (b IntentBackground) CheckDispatch(ctx context.Context, in intentdomain.Input, dest settingscontracts.IntentDestination, endpoint string, evidence *intentdomain.BackgroundEvidence) string {
	if endpoint != dest.Endpoint {
		return "background_destination_changed"
	}
	if reason := b.CheckScope(ctx, in); reason != "" {
		return reason
	}
	if reason := b.CheckRoute(ctx, dest); reason != "" {
		return reason
	}
	var reason string
	if evidence != nil && evidence.Participant != nil {
		_, reason = b.RestoreParticipant(ctx, in, dest, endpoint, evidence)
	} else if in.FixedBackground && in.FrozenParticipation == nil {
		_, _, reason = b.Restore(ctx, in, dest, evidence)
	} else if evidence != nil && len(in.Background.Memories) > 0 {
		_, reason = b.VerifyFacts(ctx, in.Task, dest, endpoint, evidence.Memories)
	}
	if reason != "" {
		return reason
	}
	if len(in.Background.Identities) > 0 && !b.RecheckIdentities(ctx, in.Task, in.Background.Identities) {
		return "background_participant_changed"
	}
	if reason := b.CheckRoute(ctx, dest); reason != "" {
		return reason
	}
	return b.CheckScope(ctx, in)
}
