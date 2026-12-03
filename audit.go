package auditing

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/model"
)

// Audit is a row of the audits table: one change to one model row.
type Audit struct {
	ID int64 `json:"id"`
	// UserType and UserID name the user that made the change, or are nil
	// when nobody was logged in.
	UserType *string `json:"user_type"`
	UserID   *int64  `json:"user_id"`
	// Event is what happened, such as created, updated or deleted.
	Event string `json:"event"`
	// AuditableType and AuditableID name the model row that changed. The
	// type is the model's morph name, such as post.
	AuditableType string `json:"auditable_type"`
	AuditableID   int64  `json:"auditable_id"`
	// OldValues and NewValues hold the attributes before and after the
	// change: a created audit has only new values, a deleted one only old.
	OldValues Values `json:"old_values"`
	NewValues Values `json:"new_values"`
	// URL is the request's full URL, or "console" outside a request.
	URL *string `json:"url"`
	// IPAddress and UserAgent describe the request's client, or are nil
	// outside a request.
	IPAddress *string `json:"ip_address"`
	UserAgent *string `json:"user_agent"`
	// Tags is the comma-separated list of the model's AuditTags, or nil.
	Tags      *string   `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName returns the table that holds audits.
func (Audit) TableName() string {
	return "audits"
}

// TagList returns the audit's tags.
func (a Audit) TagList() []string {
	if a.Tags == nil {
		return nil
	}

	return strings.FieldsFunc(*a.Tags, func(r rune) bool { return r == ',' })
}

// Modified returns each changed attribute with its "old" and "new" values,
// as the PHP package's getModified does. A created audit's attributes have
// only "new", and a deleted audit's only "old".
func (a Audit) Modified() map[string]map[string]any {
	modified := map[string]map[string]any{}
	for state, values := range map[string]Values{"old": a.OldValues, "new": a.NewValues} {
		for attribute, value := range values {
			if modified[attribute] == nil {
				modified[attribute] = map[string]any{}
			}
			modified[attribute][state] = value
		}
	}

	return modified
}

// Metadata returns what the audit records about the change itself, with the
// keys of the PHP package's getMetadata: audit_id, audit_event, audit_tags,
// audit_created_at, audit_updated_at, audit_url, audit_ip_address,
// audit_user_agent, user_id and user_type.
func (a Audit) Metadata() map[string]any {
	return map[string]any{
		"audit_id":         a.ID,
		"audit_event":      a.Event,
		"audit_tags":       a.Tags,
		"audit_created_at": a.CreatedAt,
		"audit_updated_at": a.UpdatedAt,
		"audit_url":        a.URL,
		"audit_ip_address": a.IPAddress,
		"audit_user_agent": a.UserAgent,
		"user_id":          a.UserID,
		"user_type":        a.UserType,
	}
}

// Values are a model's attributes, by column, as an audit stores them in a
// JSON text column.
type Values map[string]any

// Value encodes the values as JSON. Empty values are stored as [], as the
// PHP package stores them, so both packages read each other's rows.
func (v Values) Value() (driver.Value, error) {
	if v == nil {
		return nil, nil
	}
	if len(v) == 0 {
		return "[]", nil
	}
	encoded, err := json.Marshal(map[string]any(v))
	if err != nil {
		return nil, fmt.Errorf("auditing: %w", err)
	}

	return string(encoded), nil
}

// Scan decodes the JSON that [Values.Value] or the PHP package stored.
func (v *Values) Scan(src any) error {
	switch src := src.(type) {
	case nil:
		*v = nil
		return nil
	case string:
		return v.decode([]byte(src))
	case []byte:
		return v.decode(src)
	default:
		return fmt.Errorf("auditing: can't read values from a %T", src)
	}
}

// MarshalJSON encodes the values with encoding/json, which also encodes
// lengths of time, so a queued job can carry them.
func (v Values) MarshalJSON() ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}

	return json.Marshal(map[string]any(v))
}

// UnmarshalJSON decodes the values as [Values.Scan] does.
func (v *Values) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*v = nil
		return nil
	}

	return v.decode(data)
}

// decode reads a JSON object, or the [] that PHP writes for an empty array.
// Whole numbers become int64, so keys keep every digit, and other numbers
// float64.
func (v *Values) decode(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "[]" {
		*v = Values{}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var decoded map[string]any
	if err := decoder.Decode(&decoded); err != nil {
		return fmt.Errorf("auditing: the values aren't a JSON object: %w", err)
	}
	for key, value := range decoded {
		decoded[key] = numbers(value)
	}
	*v = decoded

	return nil
}

// numbers replaces each json.Number in value with an int64 or a float64.
func numbers(value any) any {
	switch value := value.(type) {
	case json.Number:
		if i, err := value.Int64(); err == nil {
			return i
		}
		f, _ := value.Float64()
		return f
	case map[string]any:
		for key, inner := range value {
			value[key] = numbers(inner)
		}
	case []any:
		for i, inner := range value {
			value[i] = numbers(inner)
		}
	}

	return value
}

// Audits returns the audits of the model row m, newest first.
func Audits[M any](ctx context.Context, m *M) ([]Audit, error) {
	q, err := Query(m)
	if err != nil {
		return nil, err
	}

	return q.OrderByDesc("id").Get(ctx)
}

// Query returns a query for the audits of the model row m, to filter them
// further:
//
//	updates, err := auditing.Query(&post)
//	recent, err := updates.WhereEq("event", "updated").Limit(10).Get(ctx)
func Query[M any](m *M) (*model.Builder[Audit], error) {
	id, err := keyOf(m)
	if err != nil {
		return nil, err
	}

	return model.Query[Audit]().
		WhereEq("auditable_type", model.MorphName[M]()).
		WhereEq("auditable_id", id), nil
}

// keyOf returns the integer primary key of m, which audits store in
// auditable_id.
func keyOf[M any](m *M) (int64, error) {
	if m == nil {
		return 0, fmt.Errorf("auditing: the %s is nil", reflect.TypeFor[M]())
	}
	field, err := integerKey(reflect.TypeFor[M]())
	if err != nil {
		return 0, err
	}

	return reflect.ValueOf(m).Elem().FieldByIndex(field.Index).Int(), nil
}

// integerKey returns the ID field of model type t, which must be a signed
// integer, as auditable_id is an unsigned big integer column.
func integerKey(t reflect.Type) (reflect.StructField, error) {
	field, err := model.KeyField(t)
	if err != nil {
		return field, fmt.Errorf("auditing: %w", err)
	}
	switch field.Type.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return field, nil
	}

	return field, fmt.Errorf("auditing: the %s key is a %s, but audits refer to models by an integer key", t, field.Type)
}
