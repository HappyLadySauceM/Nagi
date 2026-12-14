package intent

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	convapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conv "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

type shadowSource struct {
	contracts.LiveDecisionReader
	contracts.DecisionReader
	detail        contracts.DecisionRecord
	snap          domain.DecisionSnapshot
	reads, checks int
	denySource    bool
	retained      map[int64]bool
	revokeAt      int
}

func (s *shadowSource) Get(_ context.Context, id int64) (contracts.DecisionRecord, error) {
	if id != s.detail.ID {
		panic("wrong decision id")
	}
	return s.detail, nil
}
func (s *shadowSource) Snapshot(ctx context.Context, id int64) (domain.DecisionSnapshot, error) {
	if id != 3 {
		panic("other conversation")
	}
	s.reads++
	return s.snap, nil
}
func (s *shadowSource) DecisionScope(context.Context, int64) (string, error) {
	s.checks++
	if s.checks == s.revokeAt {
		return "changed", nil
	}
	return "stamp", nil
}
func (s *shadowSource) DecisionAuditAccess(context.Context, int64, string) (bool, bool, error) {
	return true, true, nil
}
func (s *shadowSource) DecisionRunSnapshot(context.Context, int64, contracts.LiveHistoryKey) (contracts.LiveSnapshot, error) {
	return contracts.LiveSnapshot{Position: 17, Scope: "stamp"}, nil
}
func (s *shadowSource) DecisionRunBatch(_ context.Context, bot, after int64, stamp string) (contracts.LiveBatch, error) {
	if bot != 1 || after != 17 || stamp != "stamp" {
		panic("wrong cursor")
	}
	return contracts.LiveBatch{Position: 19, Scope: stamp, Events: []contracts.DecisionRunEvent{{ConversationID: "other", Data: contracts.LiveDecisionFacts{DecisionID: 4, State: "completed"}}, {ConversationID: "group-test", Data: contracts.LiveDecisionFacts{DecisionID: 3, State: "completed"}}}}, nil
}
func (s *shadowSource) DecisionHistorySources(_ context.Context, bot int64, conversation string, ids []int64) (map[int64]bool, error) {
	if bot != 1 || conversation != "group-test" {
		panic("wrong group")
	}
	if s.retained != nil {
		return s.retained, nil
	}
	return map[int64]bool{7: !s.denySource}, nil
}

type shadowConversations struct{ convapp.Repository }

func (shadowConversations) GetConversation(_ context.Context, bot int64, kind conv.Kind, group int64) (conv.Conversation, bool, error) {
	return conv.Conversation{ID: "group-test", BotID: bot, Kind: kind, TargetID: group}, true, nil
}

func TestShadowNext(t *testing.T) {
	const endpoint = "/api/v1/intent/shadow/next?bot_id=1&group_id=2"
	for _, tc := range []struct {
		name                                        string
		enable, trusted, busy, cancel, deny, legacy bool
		revokeAt, wantStatus, wantReads             int
	}{
		{name: "disabled", wantStatus: 400}, {name: "untrusted", enable: true, wantStatus: 404}, {name: "saturated", enable: true, trusted: true, busy: true, wantStatus: 429}, {name: "cancelled", enable: true, trusted: true, cancel: true, wantStatus: 204}, {name: "source removed", enable: true, trusted: true, deny: true, wantStatus: 409, wantReads: 1}, {name: "revoked before calculation", enable: true, trusted: true, revokeAt: 3, wantStatus: 409, wantReads: 1}, {name: "revoked after calculation", enable: true, trusted: true, revokeAt: 4, wantStatus: 409, wantReads: 2}, {name: "authorized", enable: true, trusted: true, wantStatus: 200, wantReads: 2},
		{name: "historical decision remains available", enable: true, trusted: true, legacy: true, wantStatus: 200, wantReads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logger := slog.Default()
			conversations, err := convapp.NewService(shadowConversations{}, logger)
			if err != nil {
				t.Fatal(err)
			}
			repo := &shadowSource{denySource: tc.deny, revokeAt: tc.revokeAt}
			repo.detail = contracts.DecisionRecord{ID: 3, BotID: 1, ConversationID: "group-test", Decision: "silent"}
			repo.snap = domain.DecisionSnapshot{Version: domain.SnapshotVersion,
				Input: domain.SnapshotInput{DialogueVersion: domain.DialogueVersion, DialogueMetadata: &domain.MetadataSignals{},
					GroupParticipation: true,
					Task: domain.Task{Kind: "group", BotID: 1, TargetID: 2, ConversationID: "group-test",
						Message: domain.Message{MessageID: 7, SenderID: 8, Text: "sensitive fixture"}},
					Now: time.Now(), Policy: scope.Policy{Enabled: true, AllowHistoryRead: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}},
				Classification: domain.Classification{Available: true,
					GroupParticipation: &domain.GroupParticipationResult{Status: "complete", Relation: domain.GroupRelationDirected}}}
			if tc.legacy {
				repo.snap.Input.DialogueVersion = 0
			}
			cfg := &config.Config{}
			cfg.Server.TrustedDecisionAudit = tc.trusted
			cfg.Server.AdminToken = "isolated-unit-test"
			accounts := svc.NewAccounts()
			client := ob.NewClientService(nil, time.Second, logger)
			if err := client.BindIdentity(1); err != nil {
				t.Fatal(err)
			}
			if err := accounts.Add(svc.NewAccountConnection("isolated", 1, client)); err != nil {
				t.Fatal(err)
			}
			handler := NewHandler(&svc.ServiceContext{Config: cfg, Accounts: accounts, Conversation: conversations, Decisions: repo, IntentReplayer: app.NewReplayService(&app.Decider{}, repo, repo)})
			if tc.busy {
				for i := 0; i < cap(handler.shadowSlots); i++ {
					handler.shadowSlots <- struct{}{}
				}
			}
			url := endpoint
			if tc.enable {
				url += "&enable=true"
			}
			req := httptest.NewRequest(http.MethodGet, url, nil)
			req.Header.Set("Authorization", "Bearer "+cfg.Server.AdminToken)
			if tc.cancel {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			mux := http.NewServeMux()
			handler.Register(mux)
			out := httptest.NewRecorder()
			middleware.Auth(cfg.Server.AdminToken)(mux).ServeHTTP(out, req)
			body := out.Body.String()
			if out.Code != tc.wantStatus || repo.reads != tc.wantReads || strings.Contains(body, "sensitive fixture") ||
				strings.Contains(body, `"Candidate":"reply"`) != (tc.wantStatus == 200 && !tc.legacy) ||
				tc.legacy && (!strings.Contains(body, `"Candidate":"not_comparable"`) || !strings.Contains(body, `"Changed":false`)) {
				t.Fatalf("status %d reads %d output %q", out.Code, repo.reads, body)
			}
			if !tc.busy && len(handler.shadowSlots) != 0 {
				t.Fatal("slot retained")
			}
		})
	}
}

func TestShadowRequiresEveryCandidateSource(t *testing.T) {
	focus := domain.FocusTurn{SourceMessageID: -11, MessageID: -12, SourceText: "候选来源", Text: "请给出材料", ExpectedSlots: []string{"材料"}}
	other := domain.FocusTurn{SourceMessageID: -13, MessageID: -14}
	for _, tc := range []struct {
		name      string
		removed   int64
		missingID bool
		want      bool
	}{
		{name: "all retained", want: true}, {name: "selected source removed", removed: -11}, {name: "unselected source removed", removed: -13}, {name: "unselected reply removed", removed: -14}, {name: "participation evidence removed", removed: -15}, {name: "missing candidate source reference", missingID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &shadowSource{retained: map[int64]bool{7: true, -11: true, -12: true, -13: true, -14: true, -15: true}}
			delete(repo.retained, tc.removed)
			repo.detail = contracts.DecisionRecord{ID: 3, BotID: 1, ConversationID: "group-test", Decision: "silent"}
			repo.snap = domain.DecisionSnapshot{Version: domain.SnapshotVersion, Input: domain.SnapshotInput{Now: time.Now(), Task: domain.Task{Kind: "group", BotID: 1, TargetID: 2, ConversationID: "group-test", Message: domain.Message{MessageID: 7}}, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true}, Focus: &focus, FocusCandidates: []domain.FocusTurn{focus, other}, GroupParticipationEvidence: []domain.Message{{MessageID: -15}}}}
			if tc.missingID {
				repo.snap.Input.FocusCandidates[1].SourceMessageID = 0
			}
			_, ok := compareShadow(context.Background(), 1, 2, "group-test", 3, repo, repo, app.NewReplayService(&app.Decider{}, repo, repo), func() bool { return true })
			if ok != tc.want || !ok && repo.reads != 1 {
				t.Fatalf("result=%t snapshot reads=%d", ok, repo.reads)
			}
		})
	}
}
