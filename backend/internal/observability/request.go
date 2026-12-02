package observability

import "context"

type requestIDKey struct{}

func WithRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

func RequestID(ctx context.Context) *string {
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		return &id
	}
	return nil
}
