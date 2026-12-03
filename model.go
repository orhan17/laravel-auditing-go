package auditing

import (
	"context"
	"reflect"

	laravel "go.laravel.com"
	"go.laravel.com/model"
)

// Auditable is a model type that the package audits. Add one to
// [Config.Models] with [Model].
type Auditable interface {
	check() error
	typeName() string
	listeners(a *Auditor) []laravel.Listener
}

// Model returns the model type M for [Config.Models]:
//
//	auditing.New(func(cfg *auditing.Config) {
//		cfg.Models = []auditing.Auditable{
//			auditing.Model[models.Post](),
//			auditing.Model[models.User](),
//		}
//	})
//
// M must have an integer ID, which audits store in auditable_id. Its pointer
// may implement the methods below to change how it is audited, as the
// properties of the PHP package's Auditable trait do.
//
//	AuditInclude() []string           // audit only these attributes
//	AuditExclude() []string           // never audit these; replaces Config.Exclude
//	AuditEvents() []string            // replaces Config.Events
//	AuditStrict() bool                // replaces Config.Strict
//	AuditTimestamps() bool            // replaces Config.Timestamps
//	AuditThreshold() int              // replaces Config.Threshold
//	AuditTags() []string              // tags stored with each audit
//	AuditModifiers() map[string]Modifier // redact or encode attributes
//	TransformAudit(a *Audit)          // change the audit before it's stored
func Model[M any]() Auditable {
	return auditable[M]{}
}

type auditable[M any] struct{}

func (auditable[M]) check() error {
	_, err := integerKey(reflect.TypeFor[M]())

	return err
}

func (auditable[M]) typeName() string {
	return reflect.TypeFor[M]().String()
}

// listeners audit M's events at dispatch, so each audit row is written in
// the same transaction as the change it records, and rolls back with it.
func (auditable[M]) listeners(a *Auditor) []laravel.Listener {
	return []laravel.Listener{
		laravel.ListenAtDispatch(func(ctx context.Context, e model.Created[M]) error {
			return audit(ctx, a, &e.Model, "created", nil)
		}),
		laravel.ListenAtDispatch(func(ctx context.Context, e model.Updated[M]) error {
			if !changed(e.Changes) {
				return nil
			}

			return audit(ctx, a, &e.Model, "updated", e.Changes)
		}),
		laravel.ListenAtDispatch(func(ctx context.Context, e model.Deleted[M]) error {
			return audit(ctx, a, &e.Model, "deleted", nil)
		}),
	}
}

// changed reports whether an update changed more than updated_at. Laravel
// Go's model.Save refreshes updated_at even when nothing else changed, where
// Eloquent doesn't fire an updated event at all, so such an update records
// nothing.
func changed(changes []model.Change) bool {
	for _, change := range changes {
		if change.Column != "updated_at" {
			return true
		}
	}

	return false
}

// The methods a model's pointer may implement to change how it is audited.
type (
	includer    interface{ AuditInclude() []string }
	excluder    interface{ AuditExclude() []string }
	eventer     interface{ AuditEvents() []string }
	stricter    interface{ AuditStrict() bool }
	timestamper interface{ AuditTimestamps() bool }
	thresholder interface{ AuditThreshold() int }
	tagger      interface{ AuditTags() []string }
	modifierer  interface {
		AuditModifiers() map[string]Modifier
	}
	transformer interface{ TransformAudit(a *Audit) }
)

// options are the settings that audit one model row: the package's, with
// the model's own methods applied.
type options struct {
	include, exclude   []string
	events             []string
	strict, timestamps bool
	threshold          int
	modifiers          map[string]Modifier
}

// optionsOf returns the settings for the model that m points to.
func optionsOf(cfg Config, m any) options {
	o := options{
		exclude:    cfg.Exclude,
		events:     cfg.Events,
		strict:     cfg.Strict,
		timestamps: cfg.Timestamps,
		threshold:  cfg.Threshold,
	}
	if m, ok := m.(includer); ok {
		o.include = m.AuditInclude()
	}
	if m, ok := m.(excluder); ok {
		o.exclude = m.AuditExclude()
	}
	if m, ok := m.(eventer); ok {
		o.events = m.AuditEvents()
	}
	if m, ok := m.(stricter); ok {
		o.strict = m.AuditStrict()
	}
	if m, ok := m.(timestamper); ok {
		o.timestamps = m.AuditTimestamps()
	}
	if m, ok := m.(thresholder); ok {
		o.threshold = m.AuditThreshold()
	}
	if m, ok := m.(modifierer); ok {
		o.modifiers = m.AuditModifiers()
	}

	return o
}
