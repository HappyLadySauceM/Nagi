package contracts

import "context"

type IntentDestination struct {
	Endpoint    string
	Fingerprint string
}

type IntentMemoryDisclosure interface {
	IntentMemoryRouteCurrent(context.Context, IntentDestination) bool
	MayDiscloseIntentMemory(context.Context, int64, int64, IntentDestination, string) bool
}

type IntentDisclosureFence interface {
	IntentDisclosureRevision(context.Context, int64, int64, IntentDestination, bool) (int64, string)
	WithIntentDisclosure(context.Context, int64, int64, IntentDestination, bool, int64, func() error) (string, error)
}

type intentImageDestinationKey struct{}

// WithIntentImageDestination binds text dispatch to the image source's active configuration.
// WithIntentImageDestination 让文本派发同时受该图片来源的当前配置约束。
func WithIntentImageDestination(ctx context.Context, fingerprint string) context.Context {
	return context.WithValue(ctx, intentImageDestinationKey{}, fingerprint)
}

func IntentImageDestination(ctx context.Context) string {
	fingerprint, _ := ctx.Value(intentImageDestinationKey{}).(string)
	return fingerprint
}
