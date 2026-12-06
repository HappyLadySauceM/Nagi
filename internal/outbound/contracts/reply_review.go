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
