//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	directoryapp "github.com/HappyLadySauceM/Nagi/internal/directory/application"
	directorydomain "github.com/HappyLadySauceM/Nagi/internal/directory/domain"
	directoryinfra "github.com/HappyLadySauceM/Nagi/internal/directory/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	accessapp "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	accessinfra "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/infrastructure"
	memorydomain "github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/nagimcp"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestHistoricalInboundPreviewThroughMCP(t *testing.T) {
	const bot, group, speaker, bystander int64 = 938001, 938002, 938003, 938004
	const ownMemory, ownCard, role = "最喜欢栗子南瓜汤", "小岚", "你是会根据授权记忆回答的机器人。"
	const question, oldSource, oldReply = "你知道我喜欢吃什么嘛？", "nagi 在不在？", "在，小岚。"
	const bystanderText, futureText, controlText = "不公开的其他人消息", "未来的消息", "请停止回复"
	const finalReply = "你最喜欢栗子南瓜汤。"
	const crossQuestion = "nagi，你记得被引用的人喜欢玩什么吗？"
	const crossMemory = "星球探险"
	const crossCard, crossNickname = "青鸟", "小青"
	const crossResult = "我查过相关的游戏偏好。"
	var crossEnabled, crossAllowed, quoteIdentityOnly, revokeAfter atomic.Bool
	var sharedMemoryID string
	ctx := t.Context()
	pool := isolatedE4WorkerPool(t, ctx)
	pool.DB.SetMaxOpenConns(1)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, query, args...)
		must(err)
	}

	var semanticCalls, generationCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		text := string(raw)
		forbidden := []string{bystanderText, futureText}
		if !crossAllowed.Load() || quoteIdentityOnly.Load() && r.URL.Path == "/systemone" {
			forbidden = append(forbidden, strconv.FormatInt(bystander, 10), crossCard, crossNickname)
		}
		for _, denied := range forbidden {
			if strings.Contains(text, denied) {
				t.Error("model received unauthorized history or identity")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		switch r.URL.Path {
		case "/systemone":
			count := semanticCalls.Add(1)
			var wire struct {
				State intentapp.RelationShadowInput
			}
			if err := json.Unmarshal(raw, &wire); err != nil || wire.State.TriggerID == "" {
				t.Error("invalid semantic request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			choices := fixtureParticipationOptions(wire.State.TriggerID, "new_to_bot")
			choices["information_needs.personal_memory"], choices["memory_action"] = "yes", "recall"
			choices["subject_resolution"] = "resolved"
			choices["memory_subjects."+wire.State.Messages[len(wire.State.Messages)-1].Sender] = "yes"
			if crossEnabled.Load() {
				choices = fixtureParticipationOptions(wire.State.TriggerID, "new_to_bot")
				selected := ""
				for field := range fixtureQuestionSet(raw) {
					if alias, ok := strings.CutPrefix(field, "mention_roles."); ok && alias != "agent" {
						selected = alias
						choices[field] = "referent"
						break
					}
				}
				choices["information_needs.personal_memory"], choices["memory_action"], choices["memory_category"] = "yes", "recall", "game"
				choices["subject_resolution"] = "ambiguous"
				if selected != "" {
					choices["subject_resolution"], choices["memory_subjects."+selected] = "resolved", "yes"
				}
				writeFixtureParticipation(t, w, choices, fixtureQuestionSet(raw))
				return
			}
			if strings.Contains(text, controlText) {
				choices["control"] = "mute_request"
			} else {
				if len(wire.State.Interactions) != 1 || wire.State.Interactions[0].Turns[0].Kind != "general" ||
					!strings.Contains(text, ownMemory) || !strings.Contains(text, ownCard) || !strings.Contains(text, strconv.FormatInt(speaker, 10)) {
					t.Error("semantic model missing authorized historical evidence")
				}
				if count == 1 {
					choices["action"] = "to_other"
				}
			}
			writeFixtureParticipation(t, w, choices, fixtureQuestionSet(raw))
		case "/v1/chat/completions":
			generationCalls.Add(1)
			var wire struct {
				Tools    []json.RawMessage
				Messages []struct{ Role, Content string }
			}
			if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Messages) < 2 {
				t.Error("invalid generation request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			current := wire.Messages[len(wire.Messages)-1].Content
			if crossEnabled.Load() {
				expectMemory := crossAllowed.Load() && !quoteIdentityOnly.Load()
				if !strings.Contains(text, crossQuestion) || strings.Contains(text, crossMemory) != expectMemory ||
					strings.Contains(text, ownMemory) || strings.Contains(text, bystanderText) || strings.Contains(text, sharedMemoryID) {
					t.Error("shared preview dispatched denied material, a raw identifier, or omitted an authorized preference")
				}
				if crossAllowed.Load() && (!strings.Contains(current, fmt.Sprintf(`"qq_id":"%d","display_name":%q,"nickname":%q,"source":"quote"`, bystander, crossCard, crossNickname)) ||
					expectMemory && !strings.Contains(wire.Messages[0].Content, fmt.Sprintf(`"value":%q,"evidence_kind":"self_report"`, crossMemory))) {
					t.Error("shared preview lost the quoted participant identity or self-report provenance")
				}
				if revokeAfter.Load() {
					if _, err := pool.Exec(r.Context(), `UPDATE memory_shared_preferences SET disabled=true WHERE memory_id=$1`, sharedMemoryID); err != nil {
						t.Error(err)
					}
				}
			}
			if !crossEnabled.Load() && (len(wire.Tools) != 0 || len(wire.Messages) != 2 ||
				wire.Messages[1].Role != "user" || !strings.Contains(wire.Messages[0].Content, role) ||
				!strings.Contains(text, ownMemory) ||
				!strings.Contains(current, fmt.Sprintf(`"qq_id":"%d","display_name":%q,"source":"speaker"`, speaker, ownCard)) ||
				strings.Contains(text, oldSource) || strings.Contains(text, oldReply) || !strings.Contains(text, question)) {
				t.Error("generation input must contain the new question, authorized speaker and individual memory without the previous task")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			output := finalReply
			if crossEnabled.Load() {
				output = crossResult
				if crossAllowed.Load() {
					output = fmt.Sprintf("%s（%d）", output, bystander)
				}
			}
			fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", output)
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[],\"usage\":{\"prompt_tokens\":17,\"completion_tokens\":3,\"total_tokens\":20}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			t.Error("unexpected model destination")
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	policies, err := scopeinfra.NewRepo(pool)
	must(err)
	scopes, err := scopeapp.NewService(policies)
	must(err)
	policy := scopedomain.Default(scopedomain.ScopeGroup, group)
	policy.Enabled, policy.AllowHistoryRead, policy.AllowMemoryRead, policy.AllowMemoryWrite = true, true, true, true
	policy.ReplyMode = scopedomain.ModeIntentBased
	must(policies.Upsert(ctx, bot, policy))
	var conv string
	must(pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,'group',$2) RETURNING id`, bot, group).Scan(&conv))
	authEvent, allowed, err := policies.ResolveMemoryAuthorization(ctx, bot, scopedomain.ScopeGroup, group)
	must(err)
	if !allowed || authEvent <= 0 {
		t.Fatal("fixture memory authorization missing")
	}

	at := time.Now().Add(-36 * time.Hour).Truncate(time.Microsecond)
	row := func(sender, platform int64, direction, body, segments string, timestamp time.Time) int64 {
		t.Helper()
		var id int64
		must(pool.QueryRow(ctx, `INSERT INTO messages(bot_id,conversation_id,sender_id,platform_message_id,direction,text_content,segments,created_at,
  sent_status,memory_authorization_event_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,CASE WHEN $5='outgoing' THEN 'sent' END,
  CASE WHEN $5='incoming' THEN $9::bigint END) RETURNING id`,
			bot, conv, sender, platform, direction, body, segments, timestamp, authEvent).Scan(&id))
		return id
	}
	sourceRow := row(speaker, -4101, "incoming", oldSource, `[{"type":"text","data":{"text":"nagi 在不在？"}}]`, at.Add(-55915*time.Millisecond))
	replyAt := at.Add(-47637 * time.Millisecond)
	replyRow := row(bot, 4102, "outgoing", oldReply, `[{"type":"reply","data":{"id":"-4101"}}]`, replyAt)
	var jobID int64
	must(pool.QueryRow(ctx, `INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id`, sourceRow).Scan(&jobID))
	var outbound string
	must(pool.QueryRow(ctx, `INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,status,text_content,target_kind,target_id,platform_message_id)
 VALUES(gen_random_uuid(),$1,$2,$3,1,'sent',$4,'group',$5,4102) RETURNING id`, bot, conv, jobID, oldReply, group).Scan(&outbound))
	exec(`UPDATE messages SET outbound_id=$2 WHERE id=$1`, replyRow, outbound)
	exec(`INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,policy_instance,policy_version,opened_at,replied_at)
 SELECT $1,$1,$2,gen_random_uuid(),send_permit_instance,version,$3,$3
 FROM scope_policies WHERE bot_id=$4 AND scope_type='group' AND scope_id=$5`, sourceRow, replyRow, replyAt, bot, group)
	row(bystander, 4103, "incoming", bystanderText, "[]", at.Add(-time.Minute))
	row(speaker, 4104, "incoming", futureText, "[]", at.Add(4*time.Second))
	triggerRow := row(speaker, 4105, "incoming", question, "[]", at)
	controlRow := row(speaker, 4106, "incoming", controlText, fmt.Sprintf(`[{"type":"at","data":{"qq":"%d"}},{"type":"text","data":{"text":%q}}]`, bot, controlText), at.Add(2*time.Second))

	memoryRepo, err := memoryinfra.NewRepo(pool)
	must(err)
	memoryID, err := memoryRepo.Insert(ctx, memorydomain.Memory{
		BotID: bot, OwnerKey: conv, Visibility: memorydomain.VisibilityConversation, SourceConversationID: conv,
		SourceMessageID: sourceRow, SourceSenderID: speaker, SubjectType: memorydomain.SubjectUser,
		SubjectID: strconv.FormatInt(speaker, 10), Content: ownMemory, Category: "preference",
		Status: memorydomain.StatusActive, Origin: memorydomain.OriginExtraction, EvidenceKind: memorydomain.EvidenceSelfReport,
		StructuredContent: map[string]any{"profile": true, "explicit": true, "value": ownMemory},
	})
	must(err)
	exec(`INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
 VALUES(gen_random_uuid(),$1,$2,$3)`, memoryID, sourceRow, authEvent)
	directoryRepo, err := directoryinfra.NewRepo(pool)
	must(err)
	must(directoryRepo.UpsertGroupMembers(ctx, bot, group, []directorydomain.GroupMember{
		{UserID: speaker, Card: ownCard},
		{UserID: bystander, Card: crossCard, Nickname: crossNickname},
	}))
	logger := slog.New(slog.DiscardHandler)
	directory, err := directoryapp.NewService(directoryRepo, svc.NewAccounts(), logger)
	must(err)

	semantic := models.Profile{ID: "intent-fixture", Usage: "intent", Protocol: "systemone", BaseURL: upstream.URL + "/systemone", Model: "intent-fixture", Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()}
	generation := models.Profile{ID: "generation-fixture", Usage: "generation", Protocol: "openai", BaseURL: upstream.URL + "/v1", Model: "generation-fixture", Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()}
	dest, err := settingsapp.IntentModelDestination(semantic)
	must(err)
	stored := settingsdomain.Settings{
		Role:               settingsdomain.Role{BotName: "nagi"},
		Models:             models.Catalog{Initialized: true, Profiles: []models.Profile{semantic, generation}, Defaults: map[string]string{"intent": semantic.ID, "generation": generation.ID}},
		IntentMemoryGrants: []settingsdomain.IntentMemoryGrant{{BotID: bot, GroupID: group, Destination: dest.Fingerprint, Generation: 1}},
	}
	stored.Intent.Enabled, stored.AI.Enabled = true, true
	settingsRepo, err := settingsinfra.NewRepo(pool)
	must(err)
	rev, err := settingsRepo.Insert(ctx, stored, "fixture")
	must(err)
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: rev.Settings, Version: rev.Version})
	catalog, err := settingsapp.NewService(settingsapp.Options{Repository: settingsRepo, Provider: provider, Cipher: continuationTestCipher{}, Logger: logger})
	must(err)
	promptRepo, err := intentinfra.NewPromptsRepo(pool)
	must(err)
	prompt := intentdomain.BuiltinPromptFor(intentdomain.PromptKindChatReply, intentdomain.PromptProviderOpenAI)
	prompt.OpenAI.SystemPrompt = role
	published, err := promptRepo.CreateDraftVersion(ctx, intentdomain.PromptDraftInput{
		PromptID: intentdomain.PromptIDChatReply, Kind: intentdomain.PromptKindChatReply, Name: "fixture role", Provider: intentdomain.PromptProviderOpenAI,
		BotID: bot, ScopeType: intentdomain.PromptScopeAccount, Content: prompt, Source: intentdomain.PromptSourceLocal,
	})
	must(err)
	must(promptRepo.Publish(ctx, published.ID))
	prompts := intentapp.NewPromptService(promptRepo, logger, intentinfra.PromptCodec{})
	rt := &Runtime{Directory: directory, Scope: scopes, Settings: catalog, SettingsProvider: provider}
	source, preview := buildInboundPreview(pool, rt, prompts, memoryRepo)

	accessRepo, err := accessinfra.NewRepository(pool.Client)
	must(err)
	auth, err := accessapp.New(accessRepo, "fixture-admin", "fixture-research")
	must(err)
	tuple := access.Scope{BotID: bot, Kind: "group", TargetID: group, SenderID: speaker}
	client, err := auth.Create(ctx, access.ClientSettings{Name: "fixture", Scopes: []access.Scope{tuple},
		Permissions: []access.Permission{access.RealInbound, access.RealHistory, access.RealMemory, access.GenerateReply, access.RealContextReply}})
	must(err)
	handler, err := nagimcp.Mount(http.NotFoundHandler(), nagimcp.NewServer(nil, auth, source, preview), auth, "")
	must(err)
	server := httptest.NewServer(handler)
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "historical-inbound-fixture", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + nagimcp.Path, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: modelhttp.Client(server.Client(), map[string]string{"Authorization": "Bearer " + client.Token}),
	}, nil)
	must(err)
	defer session.Close()
	call := func(rowID int64, withReply bool) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: string(access.InboundEvaluate),
			Arguments: map[string]any{"row_id": strconv.FormatInt(rowID, 10), "preview_reply": withReply}})
		must(err)
		return result
	}
	result := call(triggerRow, true)
	if result.IsError {
		t.Fatalf("failed authorized review: %+v", result)
	}
	var out intent.InboundEvaluation
	decodeMCPPreview(t, result.StructuredContent, &out)
	if out.Outcome != "reply" || out.Reply != finalReply || out.ReplyPath != "history_or_memory" || out.ConversationState != "verified_candidates" ||
		out.DialogueAction == nil || out.DialogueAction.Action != "new_to_bot" ||
		out.ReplyPlan == nil || out.ReplyPlan.TaskBound || out.ReplyEvidence == nil || !out.ReplyEvidence.MemoryQueried ||
		out.ReplyEvidence.PersonalMemoryHits != 1 || out.ReplyEvidence.HistoryMessages != 0 || out.MemoryHits < 1 || out.GenerationMemoryHits < 1 || out.Generation == nil || out.Generation.Requests != 1 ||
		out.Generation.InputTokens == nil || *out.Generation.InputTokens != 17 || semanticCalls.Load() != 2 || generationCalls.Load() != 1 {
		t.Fatalf("unexpected full preview: %+v, %d semantic calls / %d generation calls", out, semanticCalls.Load(), generationCalls.Load())
	}
	audits, err := auth.ListAudit(ctx, accessapp.AuditQuery{ClientID: client.Client.ID, Limit: 5})
	must(err)
	if len(audits) != 1 || audits[0].Outcome != access.Succeeded || audits[0].Tool != access.InboundEvaluate ||
		audits[0].Scope == nil || *audits[0].Scope != tuple || audits[0].Usage.Requests != 3 {
		t.Fatalf("preview did not record the authorized target and three dispatches: %+v", audits)
	}
	out.Reply = ""
	raw, err := json.Marshal(out)
	must(err)
	for _, forbidden := range []string{strconv.FormatInt(speaker, 10), ownMemory, ownCard, oldSource, oldReply, role} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatal("structured result disclosed source content or identity")
		}
	}
	t.Run("stdio", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		binary := filepath.Join(t.TempDir(), "nagi-mcp")
		build := osexec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/nagi-mcp")
		build.Dir = "../../.."
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build stdio bridge: %v\n%s", err, output)
		}
		cmd := osexec.CommandContext(ctx, binary)
		cmd.Env = append(os.Environ(), nagimcp.TokenEnv+"="+client.Token, nagimcp.URLEnv+"="+server.URL+nagimcp.Path)
		stdio, err := mcp.NewClient(&mcp.Implementation{Name: "historical-inbound-stdio-fixture", Version: "1"}, nil).
			Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer stdio.Close()
		beforeGeneration := generationCalls.Load()
		beforeSemantic := semanticCalls.Load()
		result, err := stdio.CallTool(ctx, &mcp.CallToolParams{Name: string(access.InboundEvaluate),
			Arguments: map[string]any{"row_id": strconv.FormatInt(triggerRow, 10), "preview_reply": true}})
		if err != nil || result.IsError {
			t.Fatalf("stdio preview failed: %v", err)
		}
		var viaStdio intent.InboundEvaluation
		decodeMCPPreview(t, result.StructuredContent, &viaStdio)
		if viaStdio.Outcome != "reply" || viaStdio.Reply != finalReply || viaStdio.Generation == nil ||
			viaStdio.Generation.Requests != 1 || generationCalls.Load() != beforeGeneration+1 || semanticCalls.Load() != beforeSemantic+1 {
			t.Fatalf("unexpected stdio preview: %+v", viaStdio)
		}
		latest, err := auth.ListAudit(ctx, accessapp.AuditQuery{ClientID: client.Client.ID, Limit: 1})
		if err != nil || len(latest) != 1 || latest[0].Tool != access.InboundEvaluate ||
			latest[0].Outcome != access.Succeeded || latest[0].Usage.Requests != 2 {
			t.Fatalf("stdio call audit missing: %+v, %v", latest, err)
		}
	})
	beforeControl := generationCalls.Load()
	control := call(controlRow, true)
	if control.IsError {
		t.Fatalf("control evaluation failed: %+v", control)
	}
	out = intent.InboundEvaluation{}
	decodeMCPPreview(t, control.StructuredContent, &out)
	if out.Outcome != "silent" || out.Reply != "" || generationCalls.Load() != beforeControl {
		t.Fatalf("control evaluation generated a reply: %+v", out)
	}
	var silences int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM intent_silences WHERE bot_id=$1`, bot).Scan(&silences))
	if silences != 0 {
		t.Fatal("preview wrote live silence state")
	}
	var recallCount int
	must(pool.QueryRow(ctx, `SELECT recall_count FROM memories WHERE memory_id=$1`, memoryID).Scan(&recallCount))
	if recallCount != 0 {
		t.Fatal("preview incremented live memory usage")
	}
	exec(`INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) VALUES($1,$2,4105,$3,$3)`, bot, group, speaker)
	if result := call(triggerRow, true); !result.IsError || generationCalls.Load() != beforeControl {
		t.Fatal("a recalled historical inbound remained evaluable")
	}
	t.Run("shared quote authorization and revocation", func(t *testing.T) {
		authorBody := bystanderText + "，我喜欢玩" + crossMemory
		author := row(bystander, 4110, "incoming", authorBody, fmt.Sprintf(`[{"type":"text","data":{"text":%q}}]`, authorBody), at.Add(-time.Minute))
		crossRow := row(speaker, 4111, "incoming", crossQuestion, fmt.Sprintf(`[{"type":"reply","data":{"id":"4110"}},{"type":"at","data":{"qq":"%d"}},{"type":"text","data":{"text":%q}}]`, bot, crossQuestion), at.Add(3*time.Second))
		var err error
		sharedMemoryID, err = memoryRepo.Insert(ctx, memorydomain.Memory{
			BotID: bot, Visibility: memorydomain.VisibilityConversation, OwnerKey: conv, SourceConversationID: conv,
			SourceMessageID: author, SourceSenderID: bystander, SubjectType: memorydomain.SubjectUser, SubjectID: strconv.FormatInt(bystander, 10),
			Content: crossMemory, Category: "游戏", Status: memorydomain.StatusActive, Origin: memorydomain.OriginExtraction, EvidenceKind: memorydomain.EvidenceSelfReport,
			StructuredContent: map[string]any{"profile": true, "explicit": true, "value": crossMemory},
		})
		must(err)
		exec(`INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id) VALUES(gen_random_uuid(),$1,$2,$3)`, sharedMemoryID, author, authEvent)
		exec(`INSERT INTO memory_shared_preferences(id,memory_id,fact_version,source_message_id,authorization_event_id,verification_version,category,value,source_digest)
     SELECT gen_random_uuid(),memory_id,authorization_version,$2,$3,$4,'game',$5,encode(sha256(convert_to($6,'UTF8')),'hex')
     FROM memories WHERE memory_id=$1`, sharedMemoryID, author, authEvent, memorydomain.SharedPreferenceVerificationVersion, crossMemory, authorBody)
		crossEnabled.Store(true)
		defer crossEnabled.Store(false)
		crossDenied := call(crossRow, true)
		var denied intent.InboundEvaluation
		decodeMCPPreview(t, crossDenied.StructuredContent, &denied)
		if crossDenied.IsError || denied.SubjectResolution != intentdomain.SubjectAmbiguous || denied.ReplyEvidence == nil || denied.ReplyEvidence.MemoryHits != 0 {
			t.Fatalf("quote subject should not be established without its exact scope: %+v", denied)
		}
		mentionRow := row(speaker, 4112, "incoming", crossQuestion, fmt.Sprintf(`[{"type":"at","data":{"qq":"%d"}},{"type":"at","data":{"qq":"%d"}},{"type":"text","data":{"text":%q}}]`, bot, bystander, crossQuestion), at.Add(3500*time.Millisecond))
		mentioned := call(mentionRow, true)
		var noShare intent.InboundEvaluation
		decodeMCPPreview(t, mentioned.StructuredContent, &noShare)
		if mentioned.IsError || noShare.SubjectResolution != intentdomain.SubjectResolved || noShare.ReplyEvidence == nil ||
			noShare.ReplyEvidence.MemoryHits != 0 || len(noShare.ReplyEvidence.SubjectMaterials) != 1 ||
			noShare.ReplyEvidence.SubjectMaterials[0].Outcome != "authorization_denied" {
			t.Fatalf("verified @ received memory without the subject's exact scope: %+v", noShare)
		}
		other := tuple
		other.SenderID = bystander
		identityAuthorization, err := auth.Create(ctx, access.ClientSettings{Name: "fixture quote identity", Scopes: []access.Scope{tuple, other},
			Permissions: []access.Permission{access.RealInbound, access.RealHistory, access.GenerateReply, access.RealContextReply}})
		must(err)
		identityOnly, err := mcp.NewClient(&mcp.Implementation{Name: "authorized-identity", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: server.URL + nagimcp.Path, DisableStandaloneSSE: true, MaxRetries: -1,
			HTTPClient: modelhttp.Client(server.Client(), map[string]string{"Authorization": "Bearer " + identityAuthorization.Token}),
		}, nil)
		must(err)
		defer identityOnly.Close()
		crossAllowed.Store(true)
		quoteIdentityOnly.Store(true)
		identityResult, err := identityOnly.CallTool(ctx, &mcp.CallToolParams{Name: string(access.InboundEvaluate),
			Arguments: map[string]any{"row_id": strconv.FormatInt(crossRow, 10), "preview_reply": true}})
		must(err)
		var identity intent.InboundEvaluation
		decodeMCPPreview(t, identityResult.StructuredContent, &identity)
		if identityResult.IsError || identity.ReplyEvidence == nil || identity.ReplyEvidence.MemoryAllowed ||
			identity.ReplyEvidence.MemoryHits != 0 || identity.Reply != crossResult+"（[已隐去]）" {
			t.Fatalf("authorized quote identity without memory: %+v", identity)
		}
		quoteIdentityOnly.Store(false)
		authorization, err := auth.Create(ctx, access.ClientSettings{Name: "fixture cross", Scopes: []access.Scope{tuple, other},
			Permissions: []access.Permission{access.RealInbound, access.RealHistory, access.RealMemory, access.GenerateReply, access.RealContextReply}})
		must(err)
		full, err := mcp.NewClient(&mcp.Implementation{Name: "authorized-cross", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: server.URL + nagimcp.Path, DisableStandaloneSSE: true, MaxRetries: -1,
			HTTPClient: modelhttp.Client(server.Client(), map[string]string{"Authorization": "Bearer " + authorization.Token}),
		}, nil)
		must(err)
		defer full.Close()
		run := func() *mcp.CallToolResult {
			out, err := full.CallTool(ctx, &mcp.CallToolParams{Name: string(access.InboundEvaluate), Arguments: map[string]any{"row_id": strconv.FormatInt(crossRow, 10), "preview_reply": true}})
			must(err)
			return out
		}
		crossAllowed.Store(true)
		success := run()
		var allowed intent.InboundEvaluation
		decodeMCPPreview(t, success.StructuredContent, &allowed)
		if success.IsError || allowed.SubjectResolution != intentdomain.SubjectResolved || allowed.ReplyEvidence == nil || allowed.ReplyEvidence.MemoryHits != 1 ||
			len(allowed.ReplyEvidence.SubjectMaterials) != 1 || len(allowed.ReplyEvidence.SelectedMemoryIDs) != 0 ||
			allowed.Reply != crossResult+"（[已隐去]）" {
			t.Fatalf("authorized shared preview missing safe material metadata: %+v", allowed)
		}
		raw, err := json.Marshal(allowed)
		must(err)
		if strings.Contains(string(raw), crossMemory) || strings.Contains(string(raw), sharedMemoryID) || strings.Contains(string(raw), strconv.FormatInt(bystander, 10)) {
			t.Fatalf("structured preview disclosed a private identifier or raw preference")
		}
		revokeAfter.Store(true)
		if stale := run(); !stale.IsError || stale.StructuredContent != nil {
			t.Fatalf("revocation during generation released a stale result: %+v", stale)
		}
	})

}
