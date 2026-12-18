package nagimcp

import (
	"strconv"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

func countAnswer(n int, unit string) string {
	return strconv.Itoa(n) + " " + unit
}

func decisionAnswer(outcome, reply string) string {
	if reply != "" {
		return "已生成回复草稿，未发送"
	}
	switch outcome {
	case "reply":
		return "建议回复"
	case "silent", "silence":
		return "建议保持沉默"
	default:
		return "已完成判断"
	}
}

func inboundTurn(id int64, out intent.InboundEvaluation) access.Dialogue {
	return access.Dialogue{Question: "评估入站消息 #" + strconv.FormatInt(id, 10), Answer: decisionAnswer(out.Outcome, out.Reply), Input: out.RecordedInput, Output: out.Reply}
}

func syntheticTurn(in intent.SyntheticCase, out intent.SyntheticDecision, reply string) access.Dialogue {
	turn := access.Dialogue{Question: "判断模拟对话中的发言", Answer: decisionAnswer(out.Outcome, reply), Output: reply}
	for _, m := range in.State.Messages {
		if m.ID == in.State.TriggerID {
			turn.Input = m.Text
			break
		}
	}
	return turn
}
