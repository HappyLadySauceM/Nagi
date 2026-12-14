// Package syntheticdata embeds fictional dialogue cases and separate evaluation labels.
// syntheticdata 嵌入虚构对话样本及独立的评分标签。
package syntheticdata

import (
	"bytes"
	_ "embed"
	"io"
)

const DialogueConsistency = "dialogue-consistency"

//go:embed inputs.jsonl
var dialogueInputs []byte

//go:embed gold.jsonl
var dialogueGold []byte

func DialogueInputs() io.Reader { return bytes.NewReader(dialogueInputs) }
func DialogueGold() io.Reader   { return bytes.NewReader(dialogueGold) }
