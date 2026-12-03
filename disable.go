package auditing

import (
	"context"
	"reflect"
	"slices"
)

// without is what [Without] and [WithoutModel] turned off in a context.
type without struct {
	all    bool
	models []reflect.Type
}

type withoutKey struct{}

// Without returns a copy of ctx in which no model is audited, as the PHP
// package's withoutAuditing does. Pass it to the writes of a seeder, an
// import or a test that shouldn't leave audits:
//
//	err := model.CreateMany(auditing.Without(ctx), posts)
//
// Writes with event.Muted(ctx) aren't audited either, as they dispatch no
// model events.
func Without(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutKey{}, without{all: true})
}

// WithoutModel returns a copy of ctx in which the model type M isn't
// audited, while other models still are.
func WithoutModel[M any](ctx context.Context) context.Context {
	current, _ := ctx.Value(withoutKey{}).(without)

	return context.WithValue(ctx, withoutKey{}, without{
		all:    current.all,
		models: append(slices.Clip(current.models), reflect.TypeFor[M]()),
	})
}

// disabled reports whether ctx turned auditing off for model type t.
func disabled(ctx context.Context, t reflect.Type) bool {
	off, _ := ctx.Value(withoutKey{}).(without)

	return off.all || slices.Contains(off.models, t)
}
