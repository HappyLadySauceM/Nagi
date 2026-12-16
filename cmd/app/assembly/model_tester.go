package assembly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

type modelTester struct{ modelinfra.HTTPTester }

func (modelTester) TestModel(ctx context.Context, m models.Resolved) error {
	if m.Profile.Usage != "intent" {
		return (modelinfra.HTTPTester{}).TestModel(ctx, m)
	}
	p := m.Profile
	if p.Protocol == modelhttp.OpenAIDecisionsProtocol {
		client, err := intentinfra.NewOpenAIDecisionsClient(p.BaseURL, p.Model, m.APIKey, time.Minute, nil, p.HTTPHeaders)
		if err != nil {
			return fmt.Errorf("OpenAI Decisions 接口配置无效")
		}
		req := contracts.GroupParticipationRequest{
			State:     []byte(`{"trigger_id":"m1","messages":[{"id":"m1","sender":"u1","text":"TestBot，今天几号？"}]}`),
			TriggerID: "m1",
			Choices:   map[string][]string{"action": {"new_to_bot", "to_other"}},
		}
		if _, _, err := client.GroupParticipation(ctx, req); err != nil {
			return fmt.Errorf("OpenAI Decisions 测试失败，请检查接口、模型和凭证")
		}
		return nil
	}
	cfg := intentinfra.SystemOneConfig{HTTPHeaders: p.HTTPHeaders, Endpoint: p.BaseURL, Model: p.Model, APIKey: m.APIKey, Timeout: time.Minute, BotName: "TestBot", Thinking: p.Thinking, ReasoningEffort: p.ReasoningEffort, ContextWindow: p.ContextWindow, MaxOutputTokens: p.MaxOutputTokens}
	input := intentdomain.Input{Task: intentdomain.Task{Kind: "private", Message: intentdomain.Message{Text: "Hello TestBot"}}}
	if p.Protocol == "openai" {
		cfg.Endpoint = strings.TrimRight(p.BaseURL, "/") + "/chat/completions"
		c := intentinfra.LocalClient{Config: cfg, Client: &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
		if _, err := c.Decide(ctx, input); err != nil {
			return fmt.Errorf("意图候选评分测试失败，请检查模型、凭证和接口协议")
		}
		return nil
	}
	client, err := intentinfra.NewSystemOneClient(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return fmt.Errorf("SystemOne接口配置无效")
	}
	if _, err = client.Decide(ctx, input); err != nil {
		if errors.Is(err, intentinfra.ErrDecisionModelUnavailable) {
			return intentinfra.ErrDecisionModelUnavailable
		}
		return fmt.Errorf("SystemOne测试失败：请检查判定接口地址、服务端决策模型加载状态和凭证")
	}
	return nil
}
