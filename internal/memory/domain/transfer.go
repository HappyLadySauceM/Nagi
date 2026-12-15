package domain

import "time"

// Transfer contains only active knowledge and its source graph. Message IDs are file-local.
// 仅包含生效知识及其证据关系，消息编号只在文件内部有效。
type Transfer struct {
	Version      int
	Bot          int64
	Messages     []TransferMessage
	Facts        []TransferFact
	Observations []TransferObservation
	Relations    []TransferRelation
	Portraits    []TransferPortrait
}

type TransferMessage struct {
	ID, Platform, Sender, Target int64
	Kind, Text                   string
	At                           time.Time
}

type TransferFact struct {
	ID, Visibility, Subject, Content, Category, Evidence, Origin, Value string
	Created, Updated, Expires                                           time.Time
	Pinned, Protected, Disabled, Portable                               bool
	Confidence                                                          float64
	Primary                                                             int64
	Sources, Explicit                                                   []int64
}

type TransferObservation struct {
	ID, Dimension, Trait, Detail string
	At                           time.Time
	Sources                      []int64
}

type TransferRelation struct {
	Message, Target, Peer int64
	Kind                  string
}

type TransferPortrait struct {
	Kind, Summary, Hash string
	Subject             int64
	Count               int
}

type TransferReport struct {
	Facts, Observations, Relations, Portraits, Messages, Skipped, Unavailable int
}
