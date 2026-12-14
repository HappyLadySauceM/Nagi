package contracts

import "context"

type firstSendReviewKey struct{}
type replyInputRevisionKey struct{}

func WithReplyInputRevision(ctx context.Context, revision int) context.Context {
	return context.WithValue(ctx, replyInputRevisionKey{}, revision)
}

// WithFirstSendReview checks a group reply before committing its first outbound.
// WithFirstSendReview 在群聊回复首次出站提交之前核对新增入站。
func WithFirstSendReview(ctx context.Context, review func(context.Context) error) context.Context {
	return context.WithValue(ctx, firstSendReviewKey{}, review)
}

func FirstSendReview(ctx context.Context) func(context.Context) error {
	review, _ := ctx.Value(firstSendReviewKey{}).(func(context.Context) error)
	return review
}

func ReplyInputRevision(ctx context.Context) int {
	revision, _ := ctx.Value(replyInputRevisionKey{}).(int)
	return revision
}

type beforeOtherWriteKey struct{}

func WithBeforeOtherWrite(ctx context.Context, fence func(context.Context) error) context.Context {
	return context.WithValue(ctx, beforeOtherWriteKey{}, fence)
}

func BeforeOtherWrite(ctx context.Context) func(context.Context) error {
	fence, _ := ctx.Value(beforeOtherWriteKey{}).(func(context.Context) error)
	return fence
}

type draftRevalidationKey struct{}

// WithDraftRevalidation tells the ledger that the live caller can replace an unwritten stale draft.
// WithDraftRevalidation 告知台账当前调用方可以替换尚未写出的失效草稿。
func WithDraftRevalidation(ctx context.Context) context.Context {
	return context.WithValue(ctx, draftRevalidationKey{}, true)
}

func DraftRevalidation(ctx context.Context) bool {
	enabled, _ := ctx.Value(draftRevalidationKey{}).(bool)
	return enabled
}
