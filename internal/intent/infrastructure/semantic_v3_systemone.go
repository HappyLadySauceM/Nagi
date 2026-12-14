package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func v3Questions(in domain.SemanticV3Input) map[string]systemOneQuestion {
	questions := questionsFromSpecs(domain.ClassificationQuestions())
	target := questions[domain.QuestionTargetKey]
	target.Instructions += v3IdentityInstructions
	questions[domain.QuestionTargetKey] = target
	delete(questions, domain.QuestionResolvedKey)
	relation := domain.FocusRelationQuestion()
	questions["focus_relation"] = systemOneQuestion{Type: relation.Type, Instructions: relation.Instructions, Criteria: relation.Criteria}
	choice := func(instructions, options string) systemOneQuestion {
		q := systemOneQuestion{Type: "choice", Instructions: instructions, Criteria: map[string]string{}}
		for _, opt := range strings.Fields(options) {
			q.Criteria[opt] = opt
		}
		return q
	}
	questions["speech_act"] = choice("判断触发消息的主言语行为，区分转述、否定、插话和直接发话。", "question request answer confirmation correction material social_ack statement control unknown")
	questions["response_need"] = choice("根据真实交互义务判断是否需要机器人回应。", "required optional none unknown")
	questions["topic_relation"] = choice("判断相对于可见候选的话题关系。换话题仍可能在向同一人发话。", "same_topic new_topic_same_addressee unrelated unknown")
	questions["resolution"] = choice("结合时间和可见消息判断需求解决程度。", "unresolved partial resolved unknown")
	questions["incremental_value"] = choice("判断机器人在现在回应的增量价值。", "useful redundant unknown")
	candidate := choice("关联的可见焦点候选；无关联选 no_candidate。", "no_candidate")
	for i, c := range in.Candidates {
		candidate.Criteria["candidate_"+strconv.Itoa(i)] = c.ID
	}
	questions["focus_candidate_id"] = candidate
	for i := range 4 {
		q := choice("选择一个直接支持判断的证据消息，可依次选最多四项。当前是第"+strconv.Itoa(i+1)+"项，未使用选 no_evidence。", "no_evidence")
		for j, m := range in.Messages {
			q.Criteria["message_"+strconv.Itoa(j)] = m.ID
		}
		questions["evidence_"+strconv.Itoa(i)] = q
	}

	return questions
}

// SemanticV3SystemOnePromptHash hashes the effective SystemOne questions for this window.
// SemanticV3SystemOnePromptHash 计算当前证据窗口实际使用的 SystemOne 问题哈希。
func SemanticV3SystemOnePromptHash(in domain.SemanticV3Input) string {
	return systemOneQuestionHash(v3Questions(in))
}

func systemOneQuestionHash(questions map[string]systemOneQuestion) string {
	b, _ := json.Marshal(questions)
	return domain.PromptTextHash(string(b))
}

// DecideV3 asks all SystemOne questions for one evidence window in one request.
// DecideV3 用一次 SystemOne 请求询问一个证据窗口的全部问题。
func (c *SystemOneClient) DecideV3(ctx context.Context, in domain.SemanticV3Input) (domain.SemanticV3Result, error) {
	if !validV3Input(in) || len(in.Messages) > 254 {
		return domain.SemanticV3Result{Status: "skipped", Issues: []string{"invalid_input"}}, errors.New("semantic v3: invalid input")
	}
	questions := v3Questions(in)
	images, shape, ok := v3ImagePayload(in)
	if !ok || len(images) > 0 && strings.HasSuffix(c.cfg.Model, "decision-model-preview") {
		return domain.SemanticV3Result{Status: "skipped", Issues: []string{"unsupported_image"}}, errors.New("semantic v3: unsupported image")
	}
	state := identityWindow(in)
	answers, attempt, err := c.ask(ctx, state, questions, shape, true, images...)
	if err != nil {
		if errors.Is(err, audit.ErrModelMediaStart) {
			return domain.SemanticV3Result{Status: "skipped", Issues: []string{audit.ModelMediaStartFailureCode}}, audit.ErrModelMediaStart
		}
		return domain.SemanticV3Result{Status: "failed", Issues: []string{"model_call_failed"}}, errors.New("semantic v3: model call failed")
	}
	fields := map[string]any{"schema_version": domain.SemanticV3Schema}
	readChoice := func(key string) string {
		var answer struct{ Choice, Label, Category string }
		if json.Unmarshal(answers[key], &answer) != nil {
			return ""
		}
		for _, v := range []string{answer.Choice, answer.Label, answer.Category} {
			if v != "" {
				if _, ok := questions[key].Criteria[v]; ok {
					return v
				}
				break
			}
		}
		return ""
	}
	for _, key := range []string{"primary_scene", "target", "speech_act", "focus_relation", "message_state", "response_need", "topic_relation", "resolution", "incremental_value", "control"} {
		if v := readChoice(key); v != "" {
			fields[key] = v
		}
	}
	if v := readChoice("focus_candidate_id"); v != "" {
		if v == "no_candidate" {
			fields["focus_candidate_id"] = ""
		} else {
			fields["focus_candidate_id"] = questions["focus_candidate_id"].Criteria[v]
		}
	}
	evidence := []string{}
	for i := range 4 {
		key := "evidence_" + strconv.Itoa(i)
		v := readChoice(key)
		if v == "" {
			evidence = nil
			break
		}
		if v != "no_evidence" {
			id := questions[key].Criteria[v]
			if !slices.Contains(evidence, id) {
				evidence = append(evidence, id)
			}
		}
	}

	fields["evidence_message_ids"] = evidence
	var confidence struct{ Noul *float64 }
	if json.Unmarshal(answers["confidence"], &confidence) == nil {
		fields["confidence"] = confidence.Noul
	}
	data, _ := json.Marshal(fields)
	r := parseV3(in, data)
	r.SystemOneWire = &domain.SystemOneWire{QuestionHash: systemOneQuestionHash(questions), CallNamePresent: state.SelfNames["call_name"] != ""}
	r.Usage = attempt.Usage
	return r, nil
}
