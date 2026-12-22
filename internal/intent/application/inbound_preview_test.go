package application

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	directory "github.com/HappyLadySauceM/Nagi/internal/directory/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
)

type inboundSourceFixture struct {
	intent.InboundPreviewSource
	snapshot       intent.InboundContext
	historyAllowed bool
	revoked        bool
	memoryRevoked  bool
}

func (s *inboundSourceFixture) ReadInbound(_ context.Context, _ access.Scope, _ int64, history bool) (intent.InboundContext, error) {
	s.historyAllowed = history
	return s.snapshot, nil
}

func (s *inboundSourceFixture) RecheckInbound(context.Context, intent.InboundContext) error {
	if s.revoked {
		return access.ErrDenied
	}
	return nil
}

func (s *inboundSourceFixture) MemorySourcesCurrent(context.Context, domain.Task, []int64) (map[int64]bool, error) {
	return map[int64]bool{41: !s.memoryRevoked}, nil
}

type inboundCallFixture struct {
	grants  access.Principal
	revoked *bool
}

func (c inboundCallFixture) Check(_ context.Context, permissions ...access.Permission) error {
	if c.revoked != nil && *c.revoked {
		return access.ErrDenied
	}
	for _, permission := range permissions {
		if !c.grants.Has(permission) {
			return access.ErrDenied
		}
	}
	return nil
}

func (c inboundCallFixture) Finish(context.Context, access.Outcome, access.Usage) error { return nil }
func (c inboundCallFixture) Discard(context.Context, access.Outcome) error              { return nil }

func TestInboundPreviewAuthorizationAndProjection(t *testing.T) {
	const bot, sender, group = 10001, 20001, 30001
	tuple := access.Scope{BotID: bot, Kind: "group", TargetID: group, SenderID: sender}
	trigger := domain.Message{RowID: 42, SenderID: sender, MessageID: -114, Text: "来说明一下", CreatedAt: time.Now()}
	trigger.Segments = []ob.Segment{
		{Type: ob.SegAt, Data: map[string]string{"qq": "10001"}},
		{Type: ob.SegImage, Data: map[string]string{"url": "https://private.invalid/hidden"}},
		ob.Text(trigger.Text),
	}
	source := &inboundSourceFixture{snapshot: intent.InboundContext{Scope: tuple, Input: domain.Input{
		Task:   domain.Task{Message: trigger, BotID: bot, TargetID: group, Kind: tuple.Kind, Segments: trigger.Segments, ConversationID: "protected"},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowMemoryRead: true, ReplyMode: scope.ModeMentionOnly},
	}}}
	principal := access.Principal{Permissions: []access.Permission{access.RealInbound, access.GenerateReply}}
	var dispatched bool
	preview := NewInboundPreview(InboundPreviewOptions{
		Source: source,
		ReplyMemory: func(context.Context, memory.ProfileRequest, int64, bool, bool) (memory.CoreSnapshot, error) {
			t.Fatal("model requested ungranted memory")
			return memory.CoreSnapshot{}, nil
		},
		Models: func(_ context.Context, got access.Scope) (InboundPreviewModels, error) {
			if got != tuple {
				t.Fatalf("model route scope = %+v", got)
			}
			return InboundPreviewModels{
				BotName:              "助手",
				CheckGenerationRoute: func(context.Context) error { return nil },
				Generate: func(ctx context.Context, args intent.InboundReplyInput, guard intent.InboundDispatchGuard) (string, access.Usage, error) {
					raw, err := json.Marshal(args)
					if err != nil {
						t.Fatal(err)
					}
					s := string(raw)
					for _, sensitive := range []string{"10001", "20001", "30001", "protected", "private.invalid", "-114"} {
						if strings.Contains(s, sensitive) {
							t.Fatalf("generation projection disclosed %q: %s", sensitive, s)
						}
					}
					err = guard(ctx, func() error {
						dispatched = true
						return nil
					})
					return "完整回复", access.Usage{Requests: 1}, err
				},
			}, nil
		},
	})
	ctx := t.Context()
	if _, _, err := preview.EvaluateInbound(ctx, principal, inboundCallFixture{grants: principal}, tuple, trigger.RowID, true); !errors.Is(err, access.ErrDenied) || dispatched {
		t.Fatalf("missing real context reply permission: %v, dispatched=%v", err, dispatched)
	}
	principal.Permissions = append(principal.Permissions, access.RealContextReply)
	result, recheck, err := preview.EvaluateInbound(ctx, principal, inboundCallFixture{grants: principal}, tuple, trigger.RowID, true)
	if err != nil || !dispatched || result.Reply != "完整回复" || result.Usage.Requests != 1 || source.historyAllowed || recheck == nil {
		t.Fatalf("authorized preview: %+v %v", result, err)
	}
	source.revoked = true
	if err := recheck(ctx); !errors.Is(err, access.ErrDenied) {
		t.Fatalf("revoked context after generation: %v", err)
	}
}

func TestInboundPreviewProjectsOnlyScopedGroupIdentities(t *testing.T) {
	const bot, sender, group = 10001, 20001, 30001
	tuple := access.Scope{BotID: bot, Kind: "group", TargetID: group, SenderID: sender}
	trigger := domain.Message{RowID: 42, SenderID: sender, MessageID: -114, Text: "来说明一下", CreatedAt: time.Now()}
	trigger.Segments = []ob.Segment{
		{Type: ob.SegAt, Data: map[string]string{"qq": "10001"}},
		{Type: ob.SegImage, Data: map[string]string{"url": "https://private.invalid/hidden"}},
		ob.Text(trigger.Text),
		ob.At(20002),
		ob.Text("和"),
		ob.At(20003),
		ob.Text("的事"),
	}
	source := &inboundSourceFixture{snapshot: intent.InboundContext{Scope: tuple, Input: domain.Input{
		Task:   domain.Task{Message: trigger, BotID: bot, TargetID: group, Kind: tuple.Kind, Segments: trigger.Segments, ConversationID: "protected"},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowMemoryRead: true, ReplyMode: scope.ModeIntentBased},
	}}}
	principal := access.Principal{Permissions: []access.Permission{access.RealInbound, access.GenerateReply}, Scopes: []access.Scope{
		tuple, {BotID: bot, Kind: "group", TargetID: group, SenderID: 20002},
		{BotID: bot, Kind: "group", TargetID: group + 1, SenderID: 20003},
	}}
	var dispatched bool
	preview := NewInboundPreview(InboundPreviewOptions{
		Source: source,
		Background: IntentBackground{Grants: &inboundDisclosureFixture{t: t}, MemberIdentities: func(_ context.Context, botID, groupID int64, ids []int64) (map[int64]directory.MemberIdentity, error) {
			if botID != bot || groupID != group || !reflect.DeepEqual(ids, []int64{sender, 20002}) {
				t.Fatalf("unexpected directory lookup: %d/%d/%v", botID, groupID, ids)
			}
			return map[int64]directory.MemberIdentity{sender: {DisplayName: "发言者"}, 20002: {DisplayName: "群名片", Nickname: "平台昵称"}}, nil
		}},
		WithSemanticDisclosure: func(_ context.Context, _ InboundSemanticDisclosure, send func() error) error { return send() },
		ReplyMemory: func(context.Context, memory.ProfileRequest, int64, bool, bool) (memory.CoreSnapshot, error) {
			t.Fatal("model requested ungranted memory")
			return memory.CoreSnapshot{}, nil
		},
		Models: func(_ context.Context, got access.Scope) (InboundPreviewModels, error) {
			if got != tuple {
				t.Fatalf("model route scope = %+v", got)
			}
			return InboundPreviewModels{
				BotName: "助手",
				Decide: func(ctx context.Context, req intent.GroupParticipationRequest, guard intent.InboundDispatchGuard) ([]byte, access.Usage, error) {
					if len(req.Identities) != 0 || req.Participant != nil {
						t.Fatal("intent route received identity without the applicable grant")
					}
					roles := map[string]string{}
					for key := range req.Choices {
						if alias, ok := strings.CutPrefix(key, "mention_roles."); ok {
							roles[alias] = "referent"
							if alias == "agent" {
								roles[alias] = "addressee"
							}
						}
					}
					answer := v4Answer(req.TriggerID, "new_to_bot", map[string]any{
						"memory_category": "general", "memory_subjects": []string{}, "mention_roles": roles,
					})
					err := guard(ctx, func() error { return nil })
					return answer, access.Usage{}, err
				},
				CheckGenerationRoute: func(context.Context) error { return nil },
				Generate: func(ctx context.Context, args intent.InboundReplyInput, guard intent.InboundDispatchGuard) (string, access.Usage, error) {
					raw, err := json.Marshal(args)
					if err != nil {
						t.Fatal(err)
					}
					s := string(raw)
					for _, sensitive := range []string{"10001", "20001", "20002", "20003", "30001", "protected", "private.invalid", "-114"} {
						if strings.Contains(s, sensitive) {
							t.Fatalf("generation projection disclosed %q: %s", sensitive, s)
						}
					}
					if len(args.Identities) != 2 || args.Identities[0].QQID != "20001" || args.Identities[0].Source != "speaker" ||
						args.Identities[1].QQID != "20002" || args.Identities[1].Source != "mention" || args.Identities[1].DisplayName != "群名片" ||
						args.Identities[1].Nickname != "平台昵称" || args.Identities[1].ProjectedUserID == 0 {
						t.Fatalf("unexpected model identities: %+v", args.Identities)
					}
					err = guard(ctx, func() error {
						dispatched = true
						return nil
					})
					return "完整回复 20002", access.Usage{Requests: 1}, err
				},
			}, nil
		},
	})
	ctx := t.Context()
	if _, _, err := preview.EvaluateInbound(ctx, principal, inboundCallFixture{grants: principal}, tuple, trigger.RowID, true); !errors.Is(err, access.ErrDenied) || dispatched {
		t.Fatalf("missing real context reply permission: %v, dispatched=%v", err, dispatched)
	}
	principal.Permissions = append(principal.Permissions, access.RealContextReply)
	result, recheck, err := preview.EvaluateInbound(ctx, principal, inboundCallFixture{grants: principal}, tuple, trigger.RowID, true)
	if err != nil || !dispatched || result.Reply != "完整回复 [已隐去]" || result.Usage.Requests != 1 || source.historyAllowed || recheck == nil {
		t.Fatalf("authorized preview: %+v %v", result, err)
	}
	source.revoked = true
	if err := recheck(ctx); !errors.Is(err, access.ErrDenied) {
		t.Fatalf("revoked context after generation: %v", err)
	}
}

type inboundDisclosureFixture struct {
	t           *testing.T
	entered     bool
	inside      bool
	beforeWrite func()
}

func (f *inboundDisclosureFixture) Resolve(context.Context, int64, scope.ScopeType, int64) (scope.Policy, error) {
	return scope.Policy{Enabled: true, AllowMemoryRead: true}, nil
}

func (f *inboundDisclosureFixture) IntentMemoryRouteCurrent(context.Context, settings.IntentDestination) bool {
	return true
}

func (f *inboundDisclosureFixture) MayDiscloseIntentMemory(context.Context, int64, int64, settings.IntentDestination, string) bool {
	return true
}

func (f *inboundDisclosureFixture) IntentDisclosureRevision(_ context.Context, _, _ int64, _ settings.IntentDestination, memory bool) (int64, string) {
	if f.inside {
		f.t.Fatal("read settings while already holding the disclosure fence")
	}
	if memory {
		return 1, ""
	}
	return 0, ""
}

func (f *inboundDisclosureFixture) WithIntentDisclosure(_ context.Context, _, _ int64, _ settings.IntentDestination, withMemory bool, version int64, write func() error) (string, error) {
	if !withMemory || version != 1 {
		f.t.Fatal("disclosure fence did not bind the authorized memory grant")
	}
	f.entered, f.inside = true, true
	defer func() { f.inside = false }()
	f.beforeWrite()
	return "", write()
}

func (f *inboundDisclosureFixture) PersonalProfile(context.Context, memory.ProfileRequest) ([]memory.ProfileItem, error) {
	return []memory.ProfileItem{{ID: "preference", SourceMessageID: 41, Predicate: "food", Value: "南瓜汤", Content: "我喜欢喝南瓜汤"}}, nil
}

func TestInboundSemanticRechecksInsideDisclosureFence(t *testing.T) {
	for _, change := range []string{"call", "source", "memory"} {
		t.Run(change, func(t *testing.T) {
			tuple := access.Scope{BotID: 1, Kind: "group", TargetID: 2, SenderID: 3}
			in := domain.Input{
				Task: domain.Task{BotID: tuple.BotID, TargetID: tuple.TargetID, Kind: "group", ConversationID: "fixture",
					Message: domain.Message{RowID: 42, MessageID: 314, SenderID: tuple.SenderID, CreatedAt: time.Now(), Text: "你知道我喜欢什么吗？"}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased, AllowMemoryRead: true},
			}
			source := &inboundSourceFixture{snapshot: intent.InboundContext{Scope: tuple, Input: in}}
			var revoked, dispatched bool
			disclosure := &inboundDisclosureFixture{t: t, beforeWrite: func() {
				switch change {
				case "call":
					revoked = true
				case "source":
					source.revoked = true
				case "memory":
					source.memoryRevoked = true
				}
			}}
			principal := access.Principal{Permissions: []access.Permission{access.RealInbound, access.RealMemory}}
			call := inboundCallFixture{grants: principal, revoked: &revoked}
			preview := NewInboundPreview(InboundPreviewOptions{
				Source:     source,
				Background: IntentBackground{Grants: disclosure, Scopes: disclosure, Profiles: disclosure},
				WithSemanticDisclosure: func(ctx context.Context, input InboundSemanticDisclosure, send func() error) error {
					_, err := disclosure.WithIntentDisclosure(ctx, tuple.BotID, tuple.TargetID, input.Destination,
						input.WithMemory, input.GrantRevision, func() error {
							if err := source.RecheckInbound(ctx, input.Snapshot); err != nil {
								return err
							}
							valid, err := source.MemorySourcesCurrent(ctx, input.Snapshot.Input.Task, input.MemorySources)
							if err != nil {
								return err
							}
							for _, id := range input.MemorySources {
								if !valid[id] {
									return access.ErrDenied
								}
							}
							if err := call.Check(ctx, access.RealInbound, access.RealMemory); err != nil {
								return err
							}
							return send()
						})
					return err
				},
				Models: func(context.Context, access.Scope) (InboundPreviewModels, error) {
					return InboundPreviewModels{
						Destination: settings.IntentDestination{Endpoint: "https://fixture.invalid/", Fingerprint: "fixture"},
						Decide: func(ctx context.Context, req intent.GroupParticipationRequest, guard intent.InboundDispatchGuard) ([]byte, access.Usage, error) {
							if req.Participant == nil || len(req.Participant.Memories) != 0 {
								t.Fatal("routing must use identity without memories")
							}
							err := guard(ctx, func() error { dispatched = true; return nil })
							return nil, access.Usage{}, err
						},
					}, nil
				},
			})
			_, _, err := preview.EvaluateInbound(t.Context(), principal, call, tuple, 42, false)
			if change == "memory" {
				if !disclosure.entered || !dispatched {
					t.Fatal("unread memory blocked routing")
				}
				return
			}
			if !errors.Is(err, access.ErrDenied) || !disclosure.entered || dispatched {
				t.Fatalf("revoked disclosure: error=%v, entered=%v, dispatched=%v", err, disclosure.entered, dispatched)
			}
		})
	}
}

func TestInboundGenerationRechecksPermissionAfterContent(t *testing.T) {
	tuple := access.Scope{BotID: 1, Kind: "group", TargetID: 2, SenderID: 3}
	trigger := domain.Message{RowID: 42, MessageID: 314, SenderID: 3, CreatedAt: time.Now(), Text: "请回答"}
	trigger.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "1"}}, ob.Text(trigger.Text)}
	source := &inboundSourceFixture{snapshot: intent.InboundContext{Scope: tuple, Input: domain.Input{
		Task:   domain.Task{BotID: 1, TargetID: 2, Kind: "group", ConversationID: "fixture", Message: trigger, Segments: trigger.Segments},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeMentionOnly},
	}}}
	var revoked, dispatched, preparingWrite bool
	preview := NewInboundPreview(InboundPreviewOptions{
		Source: source,
		Models: func(context.Context, access.Scope) (InboundPreviewModels, error) {
			return InboundPreviewModels{
				CheckGenerationRoute: func(context.Context) error {
					if preparingWrite {
						revoked = true
					}
					return nil
				},
				Generate: func(ctx context.Context, _ intent.InboundReplyInput, guard intent.InboundDispatchGuard) (string, access.Usage, error) {
					preparingWrite = true
					err := guard(ctx, func() error { dispatched = true; return nil })
					return "", access.Usage{}, err
				},
			}, nil
		},
	})
	principal := access.Principal{Permissions: []access.Permission{access.RealInbound, access.GenerateReply, access.RealContextReply}}
	out, _, err := preview.EvaluateInbound(t.Context(), principal, inboundCallFixture{grants: principal, revoked: &revoked}, tuple, 42, true)
	if !errors.Is(err, access.ErrDenied) || !preparingWrite || dispatched || out.Reply != "" {
		t.Fatalf("revoked generation: error=%v, prepared=%v, dispatched=%v", err, preparingWrite, dispatched)
	}
}

func TestAddInboundUsageReportsDirectionalUnknown(t *testing.T) {
	in, out := int64(4), int64(7)
	known := access.Usage{Requests: 1, InputTokens: &in, OutputTokens: &out}
	for _, tc := range []struct {
		name            string
		calls           []access.Usage
		wantIn, wantOut *int64
	}{
		{name: "all known", calls: []access.Usage{known, known}, wantIn: new(int64(8)), wantOut: new(int64(14))},
		{name: "unknown first input", calls: []access.Usage{{Requests: 1, OutputTokens: &out}, known}, wantOut: new(int64(14))},
		{name: "unknown later output", calls: []access.Usage{known, {Requests: 1, InputTokens: &in}}, wantIn: new(int64(8))},
		{name: "unknown in both directions", calls: []access.Usage{{Requests: 1, InputTokens: &in}, {Requests: 1, OutputTokens: &out}, known}},
		{name: "skipped dispatch", calls: []access.Usage{{}, known, {}}, wantIn: &in, wantOut: &out},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got access.Usage
			var requests int64
			for _, call := range tc.calls {
				requests += call.Requests
				addInboundUsage(&got, call)
			}
			want := access.Usage{Requests: requests, InputTokens: tc.wantIn, OutputTokens: tc.wantOut}
			if !reflect.DeepEqual(got, want) || in != 4 || out != 7 {
				t.Fatalf("got %+v, want %+v; input counters %d/%d", got, want, in, out)
			}
		})
	}
}

func TestInboundReplyMaterialsKeepMatchingNumericGroupAndSpeakerIDsSeparate(t *testing.T) {
	const id = 41
	for _, kind := range []string{"group", "private"} {
		t.Run(kind, func(t *testing.T) {
			task := domain.Task{BotID: 50, TargetID: id, Kind: kind, Message: domain.Message{SenderID: id},
				ReplyPlan: &domain.ReplyPlan{Participation: domain.ParticipationRequired,
					InformationNeeds: []string{"personal_memory", "group_memory"}, SubjectResolution: domain.SubjectResolved,
					MemorySubjects: []domain.MemorySubject{{UserID: id, Alias: "member_1", Category: "general"}},
				},
			}
			materials, _ := agent.PlanReplyMaterials(task)
			snapshot := memory.CoreSnapshot{Memories: []memory.RecallItem{
				{SubjectType: "group", SubjectID: "41", Content: "群体约定"},
				{SubjectType: "user", SubjectID: "41", Content: "本人偏好"},
				{SubjectType: "user", SubjectID: "42", Content: "其他人偏好"},
			}}
			adoptInboundSpeakerMemory(&materials, snapshot, id)
			want := []agent.ReplyMaterialValue{{Value: "本人偏好"}}
			if len(materials.Subjects) == 0 || materials.Subjects[0].Source != agent.MaterialSpeaker ||
				!reflect.DeepEqual(materials.Subjects[0].Values, want) {
				t.Fatalf("speaker materials included a fact from another identity: %+v", materials)
			}
			if kind == "private" {
				if len(materials.Subjects) != 1 {
					t.Fatalf("private preview included group materials: %+v", materials)
				}
			} else if len(materials.Subjects) != 2 || materials.Subjects[1].Source != agent.MaterialGroup ||
				!reflect.DeepEqual(materials.Subjects[1].Values, []agent.ReplyMaterialValue{{Category: "group", Value: "群体约定"}}) {
				t.Fatalf("group preview omitted or misattributed the group fact: %+v", materials)
			}
		})
	}
}

type socialParticipantFixture struct {
	*inboundDisclosureFixture
	version string
}

func (f socialParticipantFixture) ImpressionSnapshot(context.Context, memory.ProfileRequest) (memory.Impression, error) {
	return memory.Impression{Intent: "语气轻松", Version: f.version}, nil
}
func TestParticipantSocialVersion(t *testing.T) {
	f := &socialParticipantFixture{&inboundDisclosureFixture{t: t}, "v1"}
	b := IntentBackground{Grants: f, Scopes: f, Profiles: f}
	in := domain.Input{UseParticipantContext: true, GroupParticipation: true, Policy: scope.Policy{AllowHistoryRead: true, AllowMemoryRead: true}, Task: domain.Task{Kind: "group", BotID: 11, TargetID: 22, ConversationID: "conversation", Message: domain.Message{RowID: 12, SenderID: 33}}}
	dest := settings.IntentDestination{}
	bg, evidence := b.PrepareParticipant(t.Context(), in, dest, "speaker")
	if bg.Participant == nil || evidence.Participant.ImpressionVersion != "" || len(bg.Participant.Memories) != 0 {
		t.Fatal(bg, evidence)
	}
	current, reason := b.RestoreParticipant(t.Context(), in, dest, "", evidence)
	if reason != "" || !reflect.DeepEqual(current, bg.Participant) {
		t.Fatal(reason, current)
	}
	f.version = "v2"
	if _, reason = b.RestoreParticipant(t.Context(), in, dest, "", evidence); reason != "" {
		t.Fatal("unread impression blocked routing")
	}
}

func (c inboundCallFixture) RecordTurn(access.Dialogue) {}

func TestInboundImagePreviewHidesTransportFallback(t *testing.T) {
	in, _ := shadowInputFixture()
	in.Task.ReplyPlan = domain.PlanReply(domain.DecisionReply, nil)
	in.Task.Message.Text = "[CQ:image,file=private-ref]"
	in.Task.Message.Segments = []ob.Segment{ob.Image("private-ref")}
	in.Task.Segments = in.Task.Message.Segments
	in.Recent = nil
	got := prepareInboundReply(in, nil)
	if got.Task.Message.Text != "[图片]" || ob.PlainText(got.Task.Segments) != "[图片]" {
		t.Fatal("image placeholder missing")
	}
}
