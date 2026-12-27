package sampling

import "context"

type effortKey struct{}

// WithEffort carries the turn's reasoning effort (low, medium, high) to the
// provider adapter. Adapters whose models take an effort level natively (the
// Anthropic adapter for adaptive-thinking models) send it as is; the others
// use the reasoning budget the same turn carries in
// llmcontracts.ReasoningConfig. "" sends none: the model's own default.
func WithEffort(ctx context.Context, effort string) context.Context {
	return context.WithValue(ctx, effortKey{}, effort)
}

// EffortFrom returns the effort WithEffort set, "" when none.
func EffortFrom(ctx context.Context) string {
	e, _ := ctx.Value(effortKey{}).(string)
	return e
}

type effortModeKey struct{}

// WithEffortMode carries how the turn's model takes its effort (a
// providers.yaml effort hint: adaptive, budget or none) to the adapter, for
// a model whose name does not tell (a gateway alias).
func WithEffortMode(ctx context.Context, mode string) context.Context {
	return context.WithValue(ctx, effortModeKey{}, mode)
}

// EffortModeFrom returns the hint WithEffortMode set, "" when none.
func EffortModeFrom(ctx context.Context) string {
	m, _ := ctx.Value(effortModeKey{}).(string)
	return m
}
