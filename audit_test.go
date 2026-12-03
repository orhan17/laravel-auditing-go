package auditing_test

import (
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/model"

	auditing "github.com/orhan17/laravel-auditing-go"
)

func TestValuesRoundTripThroughTheDatabase(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	big := int64(math.MaxInt64 - 1)
	when := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
	a := auditing.Audit{
		Event: "custom", AuditableType: "post", AuditableID: 1,
		OldValues: auditing.Values{},
		NewValues: auditing.Values{"big": big, "ratio": 0.5, "when": when, "nested": map[string]any{"n": 1}, "none": nil},
	}
	if err := model.Create(ctx, &a); err != nil {
		t.Fatal(err)
	}
	stored, err := model.Find[auditing.Audit](ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.OldValues == nil || len(stored.OldValues) != 0 {
		t.Errorf("old values = %#v, want empty", stored.OldValues)
	}
	got := stored.NewValues
	if got["big"] != big || got["ratio"] != 0.5 || got["when"] != "2026-12-03T10:30:00Z" || got["none"] != nil {
		t.Errorf("new values = %#v", got)
	}
	if nested, ok := got["nested"].(map[string]any); !ok || nested["n"] != int64(1) {
		t.Errorf("nested = %#v, want whole numbers as int64 inside objects too", got["nested"])
	}

	// A row without values reads as nil, and one that PHP wrote with [] as
	// empty values.
	if _, err := db.Exec(ctx, "update audits set old_values = null, new_values = '[]' where id = ?", a.ID); err != nil {
		t.Fatal(err)
	}
	stored, err = model.Find[auditing.Audit](ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.OldValues != nil || stored.NewValues == nil || len(stored.NewValues) != 0 {
		t.Errorf("values = %#v %#v, want nil and empty", stored.OldValues, stored.NewValues)
	}
}

func TestValuesEncodeAsJSON(t *testing.T) {
	var nilValues auditing.Values
	if v, err := nilValues.Value(); v != nil || err != nil {
		t.Errorf("nil Value() = %v, %v, want NULL", v, err)
	}
	if v, _ := (auditing.Values{}).Value(); v != "[]" {
		t.Errorf("empty Value() = %v, want []", v)
	}
	if v, _ := (auditing.Values{"a": 1, "list": []any{1.5, "x"}}).Value(); v != `{"a":1,"list":[1.5,"x"]}` {
		t.Errorf("Value() = %v", v)
	}
	if _, err := (auditing.Values{"bad": make(chan int)}).Value(); err == nil {
		t.Error("Value() of a channel succeeded")
	}

	encoded, err := (auditing.Values{"d": time.Second}).MarshalJSON()
	if err != nil || string(encoded) != `{"d":1000000000}` {
		t.Errorf("MarshalJSON() = %s, %v, want lengths of time as numbers", encoded, err)
	}
	if encoded, _ := nilValues.MarshalJSON(); string(encoded) != "null" {
		t.Errorf("nil MarshalJSON() = %s", encoded)
	}

	var decoded auditing.Values
	if err := decoded.UnmarshalJSON([]byte(`{"n":2,"f":2.5,"list":[3]}`)); err != nil {
		t.Fatal(err)
	}
	if decoded["n"] != int64(2) || decoded["f"] != 2.5 || !slices.Equal(decoded["list"].([]any), []any{int64(3)}) {
		t.Errorf("decoded = %#v", decoded)
	}
	if err := decoded.UnmarshalJSON([]byte("null")); err != nil || decoded != nil {
		t.Errorf("null decoded to %#v, %v", decoded, err)
	}
	if err := decoded.UnmarshalJSON([]byte(" [] ")); err != nil || decoded == nil || len(decoded) != 0 {
		t.Errorf("[] decoded to %#v, %v", decoded, err)
	}
	if err := decoded.Scan([]byte(`{"b":true}`)); err != nil || decoded["b"] != true {
		t.Errorf("Scan of bytes = %#v, %v", decoded, err)
	}
	if err := decoded.Scan(`"text"`); err == nil {
		t.Error("Scan of a JSON string succeeded")
	}
	if err := decoded.Scan(42); err == nil {
		t.Error("Scan of a number succeeded")
	}
}

func TestModifiedMetadataAndTags(t *testing.T) {
	a := auditing.Audit{
		ID:        7,
		Event:     "updated",
		OldValues: auditing.Values{"title": "A", "gone": 1},
		NewValues: auditing.Values{"title": "B", "added": nil},
		Tags:      new("news,,go"),
		URL:       new("console"),
		UserID:    new(int64(3)),
	}
	want := map[string]map[string]any{
		"title": {"old": "A", "new": "B"},
		"gone":  {"old": 1},
		"added": {"new": nil},
	}
	if got := a.Modified(); !maps.EqualFunc(got, want, func(x, y map[string]any) bool { return maps.Equal(x, y) }) {
		t.Errorf("Modified() = %v, want %v", got, want)
	}
	if tags := a.TagList(); !slices.Equal(tags, []string{"news", "go"}) {
		t.Errorf("TagList() = %v", tags)
	}
	if tags := (auditing.Audit{}).TagList(); tags != nil {
		t.Errorf("TagList() without tags = %v", tags)
	}
	metadata := a.Metadata()
	if metadata["audit_id"] != int64(7) || metadata["audit_event"] != "updated" || *metadata["audit_url"].(*string) != "console" || *metadata["user_id"].(*int64) != 3 {
		t.Errorf("Metadata() = %v", metadata)
	}
	if len(metadata) != 10 {
		t.Errorf("Metadata() has %d keys, want 10", len(metadata))
	}
}

func TestQueryFiltersAModelsAudits(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"title": "Bye"})
	create(t, ctx, &Post{Title: "Other"})

	q, err := auditing.Query(&post)
	if err != nil {
		t.Fatal(err)
	}
	updates, err := q.WhereEq("event", "updated").Get(ctx)
	if err != nil || len(updates) != 1 || updates[0].NewValues["title"] != "Bye" {
		t.Errorf("updates = %v, %v", updates, err)
	}

	var none *Post
	if _, err := auditing.Audits(ctx, none); err == nil {
		t.Error("Audits of a nil model succeeded")
	}
	if _, err := auditing.Query(&Token{ID: "x"}); err == nil {
		t.Error("Query of a model with a string key succeeded")
	}
}

func TestTransitionMovesAModelToAnAuditsState(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	remind := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	note := Note{Text: "draft", RemindAt: remind}
	create(t, ctx, &note)
	update(t, ctx, &note, db.Values{"text": "final", "pinned": true, "remind_at": remind.Add(time.Hour)})
	updated := audits(t, ctx, &note)[0]
	if updated.OldValues["text"] != "ZHJhZnQ=" {
		t.Fatalf("old text = %v, want it base64-encoded", updated.OldValues["text"])
	}

	values, err := auditing.Transition(&note, updated, true)
	if err != nil {
		t.Fatal(err)
	}
	update(t, ctx, &note, values)
	if note.Text != "draft" || note.Pinned || !note.RemindAt.Equal(remind) {
		t.Errorf("note = %+v, want the state before the update", note)
	}

	values, err = auditing.Transition(&note, updated, false)
	if err != nil {
		t.Fatal(err)
	}
	if values["text"] != "final" || values["pinned"] != true {
		t.Errorf("new values = %v", values)
	}
}

func TestTransitionRefusesAnotherModelsAudit(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	note, other := Note{Text: "a", RemindAt: time.Now()}, Note{Text: "b", RemindAt: time.Now()}
	create(t, ctx, &note)
	create(t, ctx, &other)
	created := audits(t, ctx, &note)[0]

	var transition *auditing.TransitionError
	if _, err := auditing.Transition(&other, created, false); !errors.As(err, &transition) || !strings.Contains(err.Error(), "ID") {
		t.Errorf("another note's audit: %v", err)
	}
	post := Post{ID: note.ID}
	if _, err := auditing.Transition(&post, created, false); !errors.As(err, &transition) || !strings.Contains(err.Error(), "note") {
		t.Errorf("another model's audit: %v", err)
	}
	article := Article{ID: 1}
	if _, err := auditing.Transition(&article, auditing.Audit{AuditableType: "news_article", AuditableID: 1}, false); !errors.As(err, &transition) || !strings.Contains(err.Error(), "card") {
		t.Errorf("a model with a redactor: %v", err)
	}

	created.NewValues["color"], created.OldValues = "red", auditing.Values{"size": 1}
	_, err := auditing.Transition(&note, created, false)
	if !errors.As(err, &transition) || !slices.Equal(transition.Incompatibilities, []string{"color", "size"}) {
		t.Errorf("unknown attributes: %v", err)
	}
	if !strings.HasSuffix(err.Error(), ": color, size") {
		t.Errorf("error = %q, want the attributes listed", err)
	}

	bad := auditing.Audit{AuditableType: "note", AuditableID: note.ID, NewValues: auditing.Values{"remind_at": "tomorrow"}}
	if _, err := auditing.Transition(&note, bad, false); err == nil {
		t.Error("a time that doesn't parse transitioned")
	}
	bad.NewValues = auditing.Values{"text": "!!"}
	if _, err := auditing.Transition(&note, bad, false); err == nil {
		t.Error("a value that doesn't decode transitioned")
	}
}

func TestRedactorsAndEncoders(t *testing.T) {
	for _, c := range []struct {
		in          any
		left, right string
	}{
		{"4111111111111111", "##############11", "41##############"},
		{"secret", "#####t", "s#####"},
		{"ab", "#b", "a#"},
		{"a", "#", "#"},
		{"", "", ""},
		{nil, "", ""},
		{12345678901, "#########01", "12#########"},
		{"пароль", "#####ь", "п#####"},
	} {
		if got := (auditing.LeftRedactor{}).Modify(c.in); got != c.left {
			t.Errorf("LeftRedactor(%v) = %q, want %q", c.in, got, c.left)
		}
		if got := (auditing.RightRedactor{}).Modify(c.in); got != c.right {
			t.Errorf("RightRedactor(%v) = %q, want %q", c.in, got, c.right)
		}
	}

	encoder := auditing.Base64Encoder{}
	if got := encoder.Modify("hi"); got != "aGk=" {
		t.Errorf("Modify = %v", got)
	}
	if got := encoder.Modify(nil); got != nil {
		t.Errorf("Modify(nil) = %v", got)
	}
	if got, err := encoder.Decode("aGk="); got != "hi" || err != nil {
		t.Errorf("Decode = %v, %v", got, err)
	}
	if got, err := encoder.Decode(nil); got != nil || err != nil {
		t.Errorf("Decode(nil) = %v, %v", got, err)
	}
}

type level int

type point struct{ X, Y int }

func TestNormalizeStoresWhatJSONCanHold(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		name   string
		in     any
		arrays bool
		want   any
		ok     bool
	}{
		{"nil", nil, false, nil, true},
		{"nil pointer", (*string)(nil), false, nil, true},
		{"pointer", new("x"), false, "x", true},
		{"named int", level(3), false, int64(3), true},
		{"duration", time.Second, false, int64(time.Second), true},
		{"uint", uint8(7), false, uint64(7), true},
		{"float", float32(0.5), false, float64(0.5), true},
		{"bool", true, false, true, true},
		{"time", when, false, when, true},
		{"time pointer", &when, false, when, true},
		{"json column", db.NewJSON([]string{"a"}), false, `["a"]`, true},
		{"bytes", []byte("raw"), false, "raw", true},
		{"binary", []byte{0xff, 0xfe}, false, nil, false},
		{"slice", []string{"a"}, false, nil, false},
		{"allowed slice", []string{"a"}, true, []string{"a"}, true},
		{"map", map[string]int{"a": 1}, false, nil, false},
		{"array", [2]int{1, 2}, false, nil, false},
		{"struct", point{1, 2}, false, point{1, 2}, true},
		{"func", func() {}, false, nil, false},
		{"encrypted", crypt.Encrypted[string]{}, false, nil, false},
		{"uuid", uuid.MustParse("0193a1f6-7c3e-7a52-9b0e-4d5c6e7f8a9b"), false, "0193a1f6-7c3e-7a52-9b0e-4d5c6e7f8a9b", true},
	} {
		got, ok := auditing.Normalize(c.in, c.arrays)
		if ok != c.ok {
			t.Errorf("%s: ok = %v, want %v", c.name, ok, c.ok)
			continue
		}
		if ok && !equal(got, c.want) {
			t.Errorf("%s: got %#v, want %#v", c.name, got, c.want)
		}
	}
}

func equal(a, b any) bool {
	if a, ok := a.([]string); ok {
		return slices.Equal(a, b.([]string))
	}

	return a == b
}
