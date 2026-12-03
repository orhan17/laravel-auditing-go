package auditing

import (
	"context"
	"database/sql/driver"
	"encoding"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/queue"
)

// Audited is the event dispatched after an audit row is stored. Inside a
// transaction, its listeners run once the transaction commits.
type Audited struct {
	Audit Audit
}

// Record stores an audit of a custom event for the model row m, such as
// "published" or "restored", with the old and new values you pass, as the
// PHP package's AuditCustom event does. The event is recorded even if the
// model's events don't list it, and modifiers don't apply to the values.
// It records nothing while auditing is off for m:
//
//	err := auditing.Record(ctx, &post, "published", map[string]any{"published_at": nil}, map[string]any{"published_at": now})
func Record[M any](ctx context.Context, m *M, event string, old, new map[string]any) error {
	a := From(ctx)
	if !a.active(ctx, reflect.TypeFor[M]()) {
		return nil
	}
	o := optionsOf(a.cfg, m)

	return a.store(ctx, m, event, o, Values(old), Values(new))
}

// audit records event for the model row m, which an update changed by
// changes.
func audit[M any](ctx context.Context, a *Auditor, m *M, event string, changes []model.Change) error {
	if !a.active(ctx, reflect.TypeFor[M]()) {
		return nil
	}
	o := optionsOf(a.cfg, m)
	if !o.audits(event) {
		return nil
	}
	old, new := attributes(a.cfg, o, reflect.ValueOf(m).Elem(), event, changes)
	for attribute, modifier := range o.modifiers {
		if value, ok := old[attribute]; ok {
			old[attribute] = modifier.Modify(value)
		}
		if value, ok := new[attribute]; ok {
			new[attribute] = modifier.Modify(value)
		}
	}

	return a.store(ctx, m, event, o, old, new)
}

// active reports whether auditing is on for model type t in ctx.
func (a *Auditor) active(ctx context.Context, t reflect.Type) bool {
	if !a.cfg.Enabled || a.Disabled() || disabled(ctx, t) {
		return false
	}
	if _, inRequest := requestOf(ctx); !inRequest && !a.cfg.Console {
		return false
	}

	return true
}

// audits reports whether one of the model's events matches event.
func (o options) audits(event string) bool {
	return slices.ContainsFunc(o.events, func(pattern string) bool {
		matched, err := path.Match(pattern, event)
		return err == nil && matched
	})
}

// store builds the audit of event and writes it, or queues it.
func (a *Auditor) store(ctx context.Context, m any, event string, o options, old, new Values) error {
	if len(old) == 0 && len(new) == 0 && !a.cfg.EmptyValues && !slices.Contains(a.cfg.AllowedEmptyValues, event) {
		return nil
	}
	if old == nil {
		old = Values{}
	}
	if new == nil {
		new = Values{}
	}
	v := reflect.ValueOf(m).Elem()
	key, _ := integerKey(v.Type())
	record := Audit{
		Event:         event,
		AuditableType: morphName(m),
		AuditableID:   v.FieldByIndex(key.Index).Int(),
		OldValues:     old,
		NewValues:     new,
		URL:           a.cfg.URL(ctx),
		IPAddress:     a.cfg.IPAddress(ctx),
		UserAgent:     a.cfg.UserAgent(ctx),
	}
	if user := a.cfg.User(ctx); user != nil {
		record.UserType, record.UserID = &user.Type, &user.ID
	}
	if m, ok := m.(tagger); ok {
		tags := strings.Join(slices.DeleteFunc(m.AuditTags(), func(tag string) bool { return tag == "" }), ",")
		if tags != "" {
			record.Tags = &tags
		}
	}
	if m, ok := m.(transformer); ok {
		m.TransformAudit(&record)
	}
	record.fit()

	if !a.cfg.Queue.Enabled {
		return write(ctx, record, o.threshold)
	}
	dispatch := queue.Delay(a.cfg.Queue.Delay)
	if a.cfg.Queue.Connection != "" {
		dispatch = dispatch.OnConnection(a.cfg.Queue.Connection)
	}
	if a.cfg.Queue.Queue != "" {
		dispatch = dispatch.OnQueue(a.cfg.Queue.Queue)
	}
	_, err := dispatch.Dispatch(ctx, WriteAudit{Audit: record, Threshold: o.threshold})

	return err
}

// Lengths of the audits table's columns, in characters.
const (
	maxUserAgent = 1023
	maxTags      = 255
)

// fit makes the request data fit the audits table. A client sends any
// User-Agent it likes, and PostgreSQL and MySQL refuse a value longer than
// its column, which would fail the write that the audit records. So the user
// agent and the tags are cut to their columns, and an IP address that isn't
// one, such as a unix socket's, isn't stored.
func (a *Audit) fit() {
	if a.UserAgent != nil {
		a.UserAgent = new(truncate(*a.UserAgent, maxUserAgent))
	}
	if a.Tags != nil && utf8.RuneCountInString(*a.Tags) > maxTags {
		// Keep whole tags where there is a comma to cut at.
		tags := truncate(*a.Tags, maxTags)
		if i := strings.LastIndexByte(tags, ','); i > 0 {
			tags = tags[:i]
		}
		a.Tags = &tags
	}
	if a.IPAddress != nil {
		if _, err := netip.ParseAddr(*a.IPAddress); err != nil {
			a.IPAddress = nil
		}
	}
}

// truncate returns s cut to at most n characters.
func truncate(s string, n int) string {
	i := 0
	for count := range s {
		if i == n {
			return s[:count]
		}
		i++
	}

	return s
}

// morphName returns the morph name of the model that m points to, as
// model.MorphName does for its type.
func morphName(m any) string {
	if named, ok := m.(interface{ MorphName() string }); ok {
		return named.MorphName()
	}

	return db.ColumnName(reflect.TypeOf(m).Elem().Name())
}

// write stores record, deletes the audits of its model row beyond
// threshold, and dispatches [Audited].
func write(ctx context.Context, record Audit, threshold int) error {
	if err := model.Create(ctx, &record); err != nil {
		return fmt.Errorf("auditing: %w", err)
	}
	if err := prune(ctx, record, threshold); err != nil {
		return err
	}

	return event.Dispatch(ctx, Audited{Audit: record})
}

// prune deletes the audits of record's model row older than the newest
// threshold ones. A threshold of 0 keeps them all.
func prune(ctx context.Context, record Audit, threshold int) error {
	if threshold <= 0 {
		return nil
	}
	ofRow := func() *model.Builder[Audit] {
		return model.Query[Audit]().
			WhereEq("auditable_type", record.AuditableType).
			WhereEq("auditable_id", record.AuditableID)
	}
	oldestKept, err := ofRow().OrderByDesc("id").Offset(threshold - 1).Value[int64](ctx, "id")
	if db.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("auditing: %w", err)
	}
	if _, err := ofRow().WhereLt("id", oldestKept).Delete(ctx); err != nil {
		return fmt.Errorf("auditing: %w", err)
	}

	return nil
}

// WriteAudit is the queued job that stores an audit when [Queue] is
// enabled. The request data and the user are resolved when the change
// happens, so the job stores them as they were.
type WriteAudit struct {
	Audit     Audit
	Threshold int
}

// Handle stores the audit.
func (j WriteAudit) Handle(ctx context.Context) error {
	return write(ctx, j.Audit, j.Threshold)
}

// Middleware runs the job through [Queue.Middleware], which the worker's
// application configured.
func (WriteAudit) Middleware() []queue.Middleware {
	return []queue.Middleware{func(ctx context.Context, next func(ctx context.Context) error) error {
		middleware := From(ctx).cfg.Queue.Middleware
		for i := len(middleware) - 1; i >= 0; i-- {
			inner, outer := next, middleware[i]
			next = func(ctx context.Context) error { return outer(ctx, inner) }
		}

		return next(ctx)
	}}
}

// attributes returns the old and new values of the model row v that event
// records.
func attributes(cfg Config, o options, v reflect.Value, event string, changes []model.Change) (old, new Values) {
	excluded := excludedColumns(o, v.Type())
	auditable := func(column string) bool {
		return !excluded[column] && (len(o.include) == 0 || slices.Contains(o.include, column))
	}
	old, new = Values{}, Values{}

	switch event {
	case "updated":
		for _, change := range changes {
			if !auditable(change.Column) {
				continue
			}
			before, okBefore := normalize(change.Old, cfg.AllowArrayValues)
			after, okAfter := normalize(change.New, cfg.AllowArrayValues)
			if okBefore && okAfter {
				old[change.Column], new[change.Column] = before, after
			}
		}
	default:
		into := new
		if event == "deleted" {
			into = old
		}
		for _, f := range db.Fields(v.Type()) {
			if !auditable(f.Column) {
				continue
			}
			field, err := v.FieldByIndexErr(f.Index)
			if err != nil {
				continue
			}
			if value, ok := normalize(field.Interface(), cfg.AllowArrayValues); ok {
				into[f.Column] = value
			}
		}
	}

	return old, new
}

// excludedColumns returns the columns of model type t that are never
// audited: the excluded ones, the ones hidden from JSON in strict mode, and
// the timestamps unless they are audited.
func excludedColumns(o options, t reflect.Type) map[string]bool {
	excluded := map[string]bool{}
	for _, column := range o.exclude {
		excluded[column] = true
	}
	if !o.timestamps {
		excluded["created_at"], excluded["updated_at"] = true, true
	}
	if o.strict {
		for _, f := range db.Fields(t) {
			if hidden(t, f.Index) {
				excluded[f.Column] = true
			}
		}
	}

	return excluded
}

// hidden reports whether the field at index, or a struct that holds it, is
// tagged json:"-", which is how a Laravel Go model hides a column such as a
// password hash.
func hidden(t reflect.Type, index []int) bool {
	for _, i := range index {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		field := t.Field(i)
		if field.Tag.Get("json") == "-" {
			return true
		}
		t = field.Type
	}

	return false
}

var timeType = reflect.TypeFor[time.Time]()

// normalize returns value as an audit stores it, and reports whether it can
// be audited at all. Pointers are followed, a database type such as
// db.JSON stores its database value, and named types become their basic
// kind, so time.Duration stores its nanoseconds. Slices, arrays and maps are
// audited only with allowArrays. A value that doesn't encode to JSON, such as
// a crypt.Encrypted column, is never audited, so a secret never reaches the
// audits table.
func normalize(value any, allowArrays bool) (any, bool) {
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, true
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil, true
	}
	value = v.Interface()

	if v.Type() == timeType {
		return value, true
	}
	if _, encrypted := value.(interface{ UsesPreviousKey() bool }); encrypted {
		return nil, false
	}
	if valuer, ok := value.(driver.Valuer); ok {
		stored, err := valuer.Value()
		if err != nil {
			return nil, false
		}
		if text, ok := stored.([]byte); ok {
			stored = string(text)
		}
		if _, ok := stored.(driver.Valuer); ok {
			return nil, false
		}

		return normalize(stored, allowArrays)
	}
	if marshaler, ok := value.(encoding.TextMarshaler); ok {
		text, err := marshaler.MarshalText()
		if err != nil {
			return nil, false
		}

		return string(text), true
	}

	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), true
	case reflect.Float32, reflect.Float64:
		return v.Float(), true
	case reflect.String:
		return v.String(), true
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			text := v.Bytes()
			return string(text), utf8.Valid(text)
		}
	}
	if !allowArrays && (v.Kind() == reflect.Slice || v.Kind() == reflect.Array || v.Kind() == reflect.Map) {
		return nil, false
	}
	if _, err := json.Marshal(value); err != nil {
		return nil, false
	}

	return value, true
}
