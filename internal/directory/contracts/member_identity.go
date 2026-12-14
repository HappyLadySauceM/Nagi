// Package contracts publishes directory snapshots to other contexts.
// contracts 向其他上下文发布目录快照。
package contracts

// MemberIdentity holds the group display name and the QQ nickname.
// MemberIdentity 保存群内显示名和 QQ 昵称。
type MemberIdentity struct {
	DisplayName string
	Nickname    string
}
