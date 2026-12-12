//go:build integration

package assembly

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

type captureReplyProbe struct {
	task    intentdomain.Task
	runtime agentcontracts.Runtime
	sentAt  []time.Time
	readyAt []time.Time
	usage   agentcontracts.Result
	calls   int
}

func (p *captureReplyProbe) Resolve(context.Context, int64, scopedomain.ScopeType, int64) (scopedomain.Policy, error) {
	return scopedomain.Policy{Enabled: true, StoreMessages: true, ReplyMode: scopedomain.ModeIntentBased}, nil
}
func (p *captureReplyProbe) ReceiptSender(int64) (agentapp.ReceiptSender, bool) { return p, true }
func (p *captureReplyProbe) SendPrivateMessageReceipt(context.Context, obdomain.UserID, ...obdomain.Segment) (int64, error) {
	panic("unexpected private delivery")
}
func (p *captureReplyProbe) SendGroupMessageReceipt(_ context.Context, _ obdomain.GroupID, _ ...obdomain.Segment) (int64, error) {
	p.sentAt = append(p.sentAt, time.Now())
	return int64(len(p.sentAt)), nil
}
func (p *captureReplyProbe) Reserve(_ context.Context, req outboundapp.Request) (outbounddomain.Record, error) {
	p.readyAt = append(p.readyAt, time.Now())
	return outbounddomain.Record{ID: req.ToolCallID, ClaimToken: p.task.ClaimToken, Sequence: len(p.sentAt) + 1}, nil
}
func (p *captureReplyProbe) MarkSending(context.Context, string, ...string) error { return nil }
func (p *captureReplyProbe) Settle(context.Context, string, outboundapp.Outcome, ...string) error {
	return nil
}
func (p *captureReplyProbe) RecordOutgoing(context.Context, string, int64, string, int64, string, string, ...string) error {
	return nil
}
func (p *captureReplyProbe) HasDelivered(context.Context, int64) (bool, error) {
	return len(p.sentAt) > 0, nil
}
func (p *captureReplyProbe) Run(ctx context.Context, request agentcontracts.Request) (agentcontracts.Result, error) {
	p.calls++
	result, err := p.runtime.Run(ctx, request)
	p.usage = result
	return result, err
}

func TestLiveReplyLatencyProbe(t *testing.T) {
	path := os.Getenv("NAGI_REPLY_LATENCY_CONFIG")
	if path == "" {
		t.Skip("NAGI_REPLY_LATENCY_CONFIG opts into the isolated live model probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cfg, err := config.Load(config.Options{File: path})
	if err != nil {
		t.Fatal("load probe configuration failed")
	}
	dsn, err := url.Parse(cfg.Database.DSN)
	if err != nil || dsn.Host == "" {
		t.Fatal("probe requires a PostgreSQL URL")
	}
	params := dsn.Query()
	params.Set("default_transaction_read_only", "on")
	dsn.RawQuery = params.Encode()
	pool, err := db.Connect(ctx, dsn.String(), 1)
	if err != nil {
		t.Fatal("connect to read-only settings failed")
	}
	defer pool.Close()
	repo, err := settingsinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	revision, found, err := repo.Load(ctx)
	if err != nil || !found {
		t.Fatal("saved settings unavailable")
	}
	vault, err := modelinfra.NewVault()
	if err != nil {
		t.Fatal("decrypt model credentials unavailable")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	alternate := os.Getenv("NAGI_REPLY_LATENCY_ALTERNATE") == "1"
	probeSettings := revision.Settings.Clone()
	if alternate {
		for i := range probeSettings.Models.Profiles {
			probeSettings.Models.Profiles[i].PlainReplyReasoningEffort = ""
		}
	}
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: probeSettings, Version: revision.Version})
	catalog, err := settingsapp.NewService(settingsapp.Options{Repository: repo, Provider: provider, Cipher: vault, Logger: log})
	if err != nil {
		t.Fatal("model catalogue unavailable")
	}
	runtime := newModelRuntime(provider, catalog, nil, nil, log)
	modelProfile, err := catalog.ResolveModel(ctx, "generation", 1, "group", 2)
	if err != nil {
		t.Fatal("resolve configured generation model failed")
	}
	var fast agentcontracts.Runtime
	if alternate && modelProfile.Profile.Model == "group/hy4-flash" {
		p := modelProfile.Profile
		fast, err = einoinfra.NewRuntime(ctx, einoinfra.Config{HTTPHeaders: p.HTTPHeaders, ProviderDefaultOutput: p.MaxOutputTokens == 0,
			BaseURL: p.BaseURL, APIKey: modelProfile.APIKey, Model: p.Model, Thinking: p.Thinking, ReasoningEffort: p.ReasoningEffort, PlainReplyReasoningEffort: "no_think",
			ContextWindow: p.ContextWindow, MaxOutputTokens: p.MaxOutputTokens, HTTPTimeout: time.Duration(p.TimeoutSeconds) * time.Second,
			Timeout: time.Duration(revision.Settings.Agent.MaxRunDurationSeconds) * time.Second,
		})
		if err != nil {
			t.Fatal("initialize the generation model with explicit direct response mode failed")
		}
	}
	t.Logf("probe generation model=%s configured_thinking=%t effort=%s", modelProfile.Profile.Model, modelProfile.Profile.Thinking, modelProfile.Profile.ReasoningEffort)
	router := newSemanticRouter(provider, catalog, log)
	decider, _, err := router.resolve(ctx)
	if err != nil {
		t.Fatal("resolve configured intent model failed")
	}
	model, ok := decider.(groupParticipationModel)
	if !ok {
		t.Fatal("configured intent model does not implement group participation")
	}

	samples := []struct{ kind, text string }{
		{"short", "用一句话说明 Go 的切片是什么。"},
		{"short", "用一句话说明素数和合数的区别。"},
		{"short", "用一句话解释影子是怎么形成的。"},
		{"long", "请先用一段独立完整的话说明 Go 中切片和数组的区别，再另起一段用文字举例解释，回答大约两百字。"},
		{"long", "请先用一段独立完整的话说明地球为何会有四季，再另起一段解释南北半球的差异，回答大约两百字。"},
		{"long", "请先用一段独立完整的话解释为什么单元测试要覆盖边界，再另起一段用文字说明两个例子，回答大约两百字。"},
	}
	if alternate {
		samples = []struct{ kind, text string }{
			{"short", "一句话说明水平仪是做什么用的。"},
			{"short", "请用一句话回答：潮汐和月球有什么关系？"},
			{"long", "解释树叶为什么一般是绿色。请先独立写出结论，再空一行写原理和一个日常例子，共约一百五十字。"},
			{"long", "为什么二分查找要求数据有序？请首段直接回答，第二段举两个能让初学者了解的简短例子。"},
			{"long", "静摩擦力和滑动摩擦力有哪些差别？先用一段话独立回答，随后空一行写生活例子和简单解释。"},
		}
	}
	for i, sample := range samples {
		window := intentapp.RelationShadowInput{SelfSender: "agent", TriggerID: "m1", Messages: []intentapp.RelationShadowMessage{
			{ID: "m1", Sender: "u1", Text: sample.text, QQ: intentapp.RelationShadowQQFacts{Mentions: []string{"agent"}}},
		}}
		modes := []string{"buffered", "candidate"}
		if i%2 == 1 {
			modes = []string{"candidate", "buffered"}
		}
		if fast != nil {
			modes = []string{"candidate", "candidate_no_think"}
			if i%2 == 1 {
				modes = []string{"candidate_no_think", "candidate"}
			}
		}
		for _, mode := range modes {
			start := time.Now()
			raw, usage, err := model.GroupParticipation(ctx, intentapp.GroupParticipationRequest(window, false))
			if err != nil {
				t.Fatalf("intent inference failed for sample %d", i+1)
			}
			answer := intentapp.ParseGroupParticipation(window, raw)
			intentMS := time.Since(start).Milliseconds()
			task := intentdomain.Task{JobID: int64(i + 1), ClaimToken: "probe", BotID: 1, Kind: "group", TargetID: 2, ConversationID: "probe",
				Message: intentdomain.Message{MessageID: int64(i + 1), SenderID: 3, Text: sample.text}}
			path := intentdomain.ReplyPath("")
			if answer.GroupParticipation != nil && answer.GroupParticipation.Status == "complete" {
				path = answer.GroupParticipation.ReplyPath
			}
			if mode != "buffered" {
				task.ReplyPath = path
			}
			var selectedRuntime agentcontracts.Runtime = runtime
			if mode == "candidate_no_think" {
				selectedRuntime = fast
			}
			probe := &captureReplyProbe{task: task, runtime: selectedRuntime}
			replier, err := agentapp.NewReplier(agentapp.Options{Runtime: probe, Scopes: probe, Senders: probe, Recorder: probe, Outbound: probe, Logger: log,
				Sending: outbounddomain.Limits{MaxMessages: 2, MaxCharsPerMessage: 500, MaxTotalChars: 1000},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := replier.ExecuteReply(ctx, task, nil); err != nil {
				t.Fatalf("reply failed for sample %d mode %s", i+1, mode)
			}
			first, last := int64(-1), int64(-1)
			if len(probe.sentAt) > 0 {
				first = probe.sentAt[0].Sub(start).Milliseconds()
				last = probe.sentAt[len(probe.sentAt)-1].Sub(start).Milliseconds()
			}
			var firstText int64 = -1
			if !probe.usage.FirstTextAt.IsZero() {
				firstText = probe.usage.FirstTextAt.Sub(start).Milliseconds()
			}
			ready := int64(-1)
			if len(probe.readyAt) > 0 {
				ready = probe.readyAt[0].Sub(start).Milliseconds()
			}
			firstPara, _, hasParagraph := strings.Cut(probe.usage.Text, "\n\n")
			t.Logf("probe sample=%d shape=%s mode=%s config=%d path=%s intent_ms=%d first_text_ms=%d first_ready_ms=%d first_paragraph_runes=%d has_paragraph=%t generated_runes=%d first_capture_ms=%d last_capture_ms=%d complete_ms=%d parts=%d intent_calls=1 generation_runs=%d tool_calls=%d intent_input=%d intent_output=%d intent_usage=%t/%t gen_input=%d gen_output=%d", i+1, sample.kind, mode, revision.Version, path, intentMS, firstText, ready, utf8.RuneCountInString(firstPara), hasParagraph, utf8.RuneCountInString(probe.usage.Text), first, last, time.Since(start).Milliseconds(), len(probe.sentAt), probe.calls, len(probe.usage.ToolRuns), usage.InputTokens, usage.OutputTokens, usage.InputValue() != nil, usage.OutputValue() != nil, probe.usage.InputUsage, probe.usage.OutputUsage)
		}
	}
}

func TestLegacyParticipationReplayUsesFrozenPromptOnlyForSameWindow(t *testing.T) {
	window := intentapp.RelationShadowInput{TriggerID: "m1", SelfSender: "agent",
		Messages: []intentapp.RelationShadowMessage{{ID: "m1", Sender: "member_1", Text: "saved trigger"}}}
	legacy := intentapp.GroupParticipationRequest(window, false)
	delete(legacy.Choices, "addressee")
	delete(legacy.Choices, "task_scope")
	legacy.Choices["relation"] = []string{"directed_to_nagi", "no_response"}
	legacy.TurnCandidates = nil
	legacy.FrozenPrompt = `{"relation":{"type":"choice","criteria":{"directed_to_nagi":"legacy choice"}}}`
	saved := captureParticipationCall(legacy, "model-fingerprint", "jev", "decision-model")
	replay := participationCallRequest(window, false, &saved, nil)
	if actual := captureParticipationCall(replay, "model-fingerprint", "jev", "decision-model"); !sameParticipationCall(&saved, actual) {
		t.Fatal("replay changed the frozen request or rendered questions")
	}
	altered := saved
	altered.PromptHash = "corrupt"
	if actual := captureParticipationCall(participationCallRequest(window, false, &altered, nil), "model-fingerprint", "jev", "decision-model"); sameParticipationCall(&altered, actual) {
		t.Fatal("accepted a mismatching prompt digest")
	}
	window.Messages[0].Text = "different authorized state"
	if actual := participationCallRequest(window, false, &saved, nil); actual.FrozenPrompt != "" {
		t.Fatal("loaded an old prompt for changed evidence")
	}
}
