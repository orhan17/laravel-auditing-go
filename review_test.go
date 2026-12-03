package auditing_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/queue"

	auditing "github.com/orhan17/laravel-auditing-go"
)

// Any client picks its own User-Agent. One longer than the user_agent column
// must not fail the write it audits: PostgreSQL and MySQL reject it, and a
// write outside a transaction is already saved by then, with no audit.
func TestALongUserAgentDoesNotBreakAnAuditedWrite(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	post := Post{Title: "Hello"}
	create(t, ctx, &post)

	agent := strings.Repeat("é", 1100)
	client.WithHeader("User-Agent", agent).PutJSON("/api/posts/"+itoa(post.ID), nil).AssertOK()

	found := audits(t, ctx, &post)
	if len(found) != 2 || found[0].Event != "updated" {
		t.Fatalf("the audits are %+v", found)
	}
	stored := deref(found[0].UserAgent).(string)
	if utf8.RuneCountInString(stored) != 1023 || !strings.HasPrefix(agent, stored) {
		t.Fatalf("stored a user agent of %d characters", utf8.RuneCountInString(stored))
	}
	if fresh, _ := model.Find[Post](ctx, post.ID); fresh.Title != "Renamed" {
		t.Fatalf("the post is %q", fresh.Title)
	}
}

// Tags built from model data are cut to the tags column, at a comma, so
// the audit keeps whole tags.
func TestLongTagsAreCutToTheColumn(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	article := Article{Title: "Hello", Slug: strings.Repeat("s", 255)}
	create(t, ctx, &article)

	found := audits(t, ctx, &article)
	if len(found) != 1 || deref(found[0].Tags) != "news" {
		t.Fatalf("the tags are %v", deref(found[0].Tags))
	}
}

// An address that isn't an IP address, such as a unix socket's, doesn't fit
// an inet column, so it isn't stored.
func TestAnIPAddressThatIsntOneIsNotStored(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.IPAddress = func(context.Context) *string { return new("@") }
	})
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	if found := audits(t, ctx, &post); found[0].IPAddress != nil {
		t.Fatalf("stored the IP address %q", *found[0].IPAddress)
	}
}

// A Go model hides its password hash with json:"-", so the default audits
// leave such fields out.
func TestHiddenAttributesAreLeftOutByDefault(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	post := Post{Title: "Hello", Secret: "s3cret"}
	create(t, ctx, &post)
	if _, audited := audits(t, ctx, &post)[0].NewValues["secret"]; audited {
		t.Fatal("the hidden secret is audited by default")
	}
}

// The jobs that write queued audits run through Queue.Middleware, in order,
// such as tenancy.Job, which writes a tenant's audit to its database.
func TestQueuedAuditsRunThroughTheQueueMiddleware(t *testing.T) {
	var ran []string
	step := func(name string) queue.Middleware {
		return func(ctx context.Context, next func(ctx context.Context) error) error {
			ran = append(ran, name)
			return next(ctx)
		}
	}
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Queue.Enabled = true
		cfg.Queue.Middleware = []queue.Middleware{step("first"), step("second")}
	})
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	if len(audits(t, ctx, &post)) != 1 || !slices.Equal(ran, []string{"first", "second"}) {
		t.Fatalf("the middleware ran %v", ran)
	}
}

// LegacyPost is a post shared with a PHP application without a morph map,
// which stores the class name in auditable_type.
type LegacyPost struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Body        *string    `json:"body"`
	Votes       int        `json:"votes"`
	Secret      string     `json:"-"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (LegacyPost) TableName() string  { return "posts" }
func (*LegacyPost) MorphName() string { return `App\Models\Post` }

// With a MorphName that returns the PHP class, Go finds the audits PHP wrote
// and writes the type PHP reads, and Transition reads PHP's dates.
func TestAuditsSharedWithAPHPApplication(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Models = append(cfg.Models, auditing.Model[LegacyPost]())
	})
	ctx := auditing.WithoutModel[Post](client.Context())

	post := LegacyPost{Title: "New"}
	create(t, auditing.Without(ctx), &post)
	php := auditing.Audit{
		Event:         "updated",
		AuditableType: `App\Models\Post`,
		AuditableID:   post.ID,
		OldValues:     auditing.Values{"title": "Old", "published_at": "2024-01-01 10:00:00"},
		NewValues:     auditing.Values{"title": "New", "published_at": nil},
	}
	create(t, auditing.Without(ctx), &php)

	update(t, ctx, &post, db.Values{"votes": 2})
	found := audits(t, ctx, &post)
	if len(found) != 2 || found[0].AuditableType != `App\Models\Post` || found[1].ID != php.ID {
		t.Fatalf("the audits are %+v", found)
	}

	values, err := auditing.Transition(&post, found[1], true)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := values["published_at"].(time.Time); !ok || !at.Equal(time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("published_at is %v", values["published_at"])
	}

	// A date column's value has no time at all.
	dated := found[1]
	dated.OldValues = auditing.Values{"published_at": "2024-01-02"}
	if values, err = auditing.Transition(&post, dated, true); err != nil {
		t.Fatal(err)
	}
	if at, ok := values["published_at"].(time.Time); !ok || !at.Equal(time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("published_at is %v", values["published_at"])
	}
}

// Laravel Go writes a model's struct as the caller holds it, so the old
// values of an update are the struct's. This pins that: load a model before
// Update, or the audit records the zero values of a partial struct.
func TestOldValuesComeFromTheCallersStruct(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	post := Post{Title: "Real title"}
	create(t, ctx, &post)

	partial := Post{ID: post.ID}
	update(t, ctx, &partial, db.Values{"title": "Changed"})
	if old := audits(t, ctx, &post)[0].OldValues["title"]; old != "" {
		t.Fatalf("the old title is %q", old)
	}

	loaded, err := model.Find[Post](ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	update(t, ctx, &loaded, db.Values{"title": "Again"})
	if old := audits(t, ctx, &post)[0].OldValues["title"]; old != "Changed" {
		t.Fatalf("the old title is %q", old)
	}
}
