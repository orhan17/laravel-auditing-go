package auditing

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

// TransitionError is returned by [Transition] when an audit can't move the
// model to its state.
type TransitionError struct {
	Message string
	// Incompatibilities are the audit's attributes that the model has no
	// column for.
	Incompatibilities []string
}

func (e *TransitionError) Error() string {
	if len(e.Incompatibilities) == 0 {
		return "auditing: " + e.Message
	}

	return fmt.Sprintf("auditing: %s: %s", e.Message, strings.Join(e.Incompatibilities, ", "))
}

// Transition returns the values that move the model row m to the state that
// audit recorded, after the change, or before it with old. Pass them to
// model.Update to write them, which records an audit of its own:
//
//	values, err := auditing.Transition(&post, audit, true)
//	if err != nil {
//		return err
//	}
//	err = model.Update(ctx, &post, values)
//
// The audit must belong to m, its attributes must be m's columns, and m
// must have no modifier that loses values, such as a redactor. Values that
// a [Decoder] encoded are decoded.
func Transition[M any](m *M, audit Audit, old bool) (db.Values, error) {
	id, err := keyOf(m)
	if err != nil {
		return nil, err
	}
	if name := model.MorphName[M](); audit.AuditableType != name {
		return nil, &TransitionError{Message: fmt.Sprintf("expected an audit of a %s, got one of a %s", name, audit.AuditableType)}
	}
	if audit.AuditableID != id {
		return nil, &TransitionError{Message: fmt.Sprintf("expected an audit of the %s with ID %d, got one of ID %d", audit.AuditableType, id, audit.AuditableID)}
	}
	var modifiers map[string]Modifier
	if m, ok := any(m).(modifierer); ok {
		modifiers = m.AuditModifiers()
	}
	for attribute, modifier := range modifiers {
		if _, ok := modifier.(Decoder); !ok {
			return nil, &TransitionError{Message: fmt.Sprintf("the %s modifier of %s loses its values, so the model can't transition", attribute, audit.AuditableType)}
		}
	}

	t := reflect.TypeFor[M]()
	fields := map[string]reflect.Type{}
	for _, f := range db.Fields(t) {
		fields[f.Column] = t.FieldByIndex(f.Index).Type
	}
	from := audit.NewValues
	if old {
		from = audit.OldValues
	}
	var incompatible []string
	for attribute := range audit.Modified() {
		if _, ok := fields[attribute]; !ok {
			incompatible = append(incompatible, attribute)
		}
	}
	if len(incompatible) > 0 {
		slices.Sort(incompatible)
		return nil, &TransitionError{Message: fmt.Sprintf("the audit has attributes that a %s doesn't", audit.AuditableType), Incompatibilities: incompatible}
	}

	values := db.Values{}
	for attribute, value := range from {
		if decoder, ok := modifiers[attribute].(Decoder); ok {
			if value, err = decoder.Decode(value); err != nil {
				return nil, err
			}
		}
		if value, err = timeFor(fields[attribute], value); err != nil {
			return nil, err
		}
		values[attribute] = value
	}

	return values, nil
}

// timeLayouts are the forms of a time in an audit's values: RFC 3339, as
// this package writes it, and the database forms that the PHP package writes,
// such as 2024-01-01 10:00:00.
var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", time.DateOnly}

// timeFor parses value when the field is a time, as JSON stores times as
// text. A PHP time has no zone, so it is read as UTC, Laravel's default
// app.timezone.
func timeFor(field reflect.Type, value any) (any, error) {
	text, ok := value.(string)
	if !ok || (field != timeType && field != reflect.PointerTo(timeType)) {
		return value, nil
	}
	var err error
	for _, layout := range timeLayouts {
		var parsed time.Time
		if parsed, err = time.Parse(layout, text); err == nil {
			return parsed, nil
		}
	}

	return nil, fmt.Errorf("auditing: %q is not a time", text)
}
