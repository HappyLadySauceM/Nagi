package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

type decisionsRequestKey struct{}

// DecisionHTTPError carries only the status, without a response body.
// DecisionHTTPError 仅保留响应状态码，不包含响应正文。
type DecisionHTTPError int

func (e DecisionHTTPError) Error() string {
	return fmt.Sprintf("openai decisions: unexpected status %d", int(e))
}

type OpenAIDecisionsClient struct {
	client *http.Client
	apiKey string
}

// NewOpenAIDecisionsClient binds native Decisions requests to the official endpoint.
// NewOpenAIDecisionsClient 将原生 Decisions 请求绑定到官方端点。
func NewOpenAIDecisionsClient(endpoint, model, apiKey string, timeout time.Duration, transport http.RoundTripper, headers map[string]string) (*OpenAIDecisionsClient, error) {
	if endpoint != modelhttp.OpenAIDecisionsEndpoint || model != modelhttp.OpenAIDecisionsModel || timeout <= 0 {
		return nil, errors.New("intent: invalid OpenAI Decisions configuration")
	}
	if transport == nil {
		transport = NewRequestTransport()
	}
	client := modelhttp.Client(&http.Client{Timeout: timeout, Transport: transport}, headers)
	return &OpenAIDecisionsClient{client: client, apiKey: apiKey}, nil
}

func (c *OpenAIDecisionsClient) ParticipationModelIdentity() (string, string) {
	return modelhttp.OpenAIDecisionsProtocol, modelhttp.OpenAIDecisionsModel
}

func (c *OpenAIDecisionsClient) Decide(context.Context, domain.Input) (domain.Classification, error) {
	return domain.Unavailable(domain.RetiredIntentPolicy, 0, 0), nil
}

type decisionsChoice struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

type decisionsQuestion struct {
	Name         string            `json:"name"`
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Choices      []decisionsChoice `json:"choices"`
}

func decisionsQuestions(specs map[string]systemOneQuestion) ([]decisionsQuestion, map[string]string, error) {
	questions := make([]decisionsQuestion, 0, len(specs))
	fixed := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[name]
		if name == "" || spec.Type != "choice" || len(spec.Criteria) < 1 || len(spec.Criteria) > 255 {
			return nil, nil, errors.New("intent: invalid OpenAI Decisions question")
		}
		if len(spec.Criteria) == 1 {
			for value := range spec.Criteria {
				fixed[name] = value
			}
			continue
		}
		question := decisionsQuestion{Name: name, Type: spec.Type, Instructions: spec.Instructions}
		for _, value := range slices.Sorted(maps.Keys(spec.Criteria)) {
			question.Choices = append(question.Choices, decisionsChoice{Value: value, Description: spec.Criteria[value]})
		}
		questions = append(questions, question)
	}
	if len(questions) > 400 {
		return nil, nil, errors.New("intent: too many OpenAI Decisions questions")
	}
	return questions, fixed, nil
}

func (c *OpenAIDecisionsClient) GroupParticipation(ctx context.Context, req contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	specs := groupParticipationQuestions(req)
	questions, selected, err := decisionsQuestions(specs)
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	state, err := req.ModelState()
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	if len(questions) == 0 {
		raw, err := encodeScopedParticipation(req, selected)
		return raw, domain.SemanticUsage{}, err
	}
	body, err := json.Marshal(struct {
		Model     string              `json:"model"`
		Input     string              `json:"input"`
		Questions []decisionsQuestion `json:"questions"`
	}{Model: modelhttp.OpenAIDecisionsModel, Input: string(state), Questions: questions})
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	ctx, generation := startIntentModel(ctx, modelhttp.OpenAIDecisionsModel, body)
	defer generation.End()
	request, err := http.NewRequestWithContext(context.WithValue(ctx, decisionsRequestKey{}, true), http.MethodPost, modelhttp.OpenAIDecisionsEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, domain.SemanticUsage{}, err
	}
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, domain.SemanticUsage{}, fmt.Errorf("openai decisions: request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, domain.SemanticUsage{}, DecisionHTTPError(response.StatusCode)
	}
	var result struct {
		Answers json.RawMessage `json:"answers"`
		Usage   json.RawMessage `json:"usage"`
	}
	if err := decodeSemanticResponse(ctx, response.Body, &result, true); err != nil {
		return nil, domain.SemanticUsage{}, contracts.ErrParticipationInvalidAnswer
	}
	usage := parseSemanticUsage(result.Usage)
	var answers []struct {
		Name   string          `json:"name"`
		Type   string          `json:"type"`
		Choice json.RawMessage `json:"choice"`
	}
	if json.Unmarshal(result.Answers, &answers) != nil || len(answers) != len(questions) {
		return nil, usage, contracts.ErrParticipationInvalidAnswer
	}
	for _, answer := range answers {
		var choice string
		_, duplicate := selected[answer.Name]
		_, valid := specs[answer.Name]
		if duplicate || !valid || answer.Type != "choice" || json.Unmarshal(answer.Choice, &choice) != nil || choice == "" {
			return nil, usage, contracts.ErrParticipationInvalidAnswer
		}
		if _, valid = specs[answer.Name].Criteria[choice]; !valid {
			return nil, usage, contracts.ErrParticipationInvalidAnswer
		}
		selected[answer.Name] = choice
	}
	raw, err := encodeScopedParticipation(req, selected)
	return raw, usage, err
}
