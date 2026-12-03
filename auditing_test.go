package auditing_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/web"

	auditing "github.com/orhan17/laravel-auditing-go"
)

func TestCreatesUpdatesAndDeletesAreAudited(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	post := Post{Title: "Hello", Body: new("First"), Votes: 3, Secret: "s3cret"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"title": "Hello again", "votes": 4})
	if err := model.Delete(ctx, &post); err != nil {
		t.Fatal(err)
	}

	found := audits(t, ctx, &post)
	if events := []string{found[0].Event, found[1].Event, found[2].Event}; !slices.Equal(events, []string{"deleted", "updated", "created"}) {
		t.Fatalf("events = %v, want deleted, updated, created", events)
	}
	deleted, updated, created := found[0], found[1], found[2]

	wantNew := auditing.Values{"id": post.ID, "title": "Hello", "body": "First", "votes": int64(3), "published_at": nil}
	if !maps.Equal(created.NewValues, wantNew) || len(created.OldValues) != 0 {
		t.Errorf("created old = %v, new = %v, want new %v", created.OldValues, created.NewValues, wantNew)
	}
	if want := (auditing.Values{"title": "Hello", "votes": int64(3)}); !maps.Equal(updated.OldValues, want) {
		t.Errorf("updated old = %v, want %v", updated.OldValues, want)
	}
	if want := (auditing.Values{"title": "Hello again", "votes": int64(4)}); !maps.Equal(updated.NewValues, want) {
		t.Errorf("updated new = %v, want %v", updated.NewValues, want)
	}
	if deleted.OldValues["title"] != "Hello again" || len(deleted.NewValues) != 0 {
		t.Errorf("deleted old = %v, new = %v", deleted.OldValues, deleted.NewValues)
	}

	for _, a := range found {
		if a.AuditableType != "post" || a.AuditableID != post.ID {
			t.Errorf("%s audit is of %s %d, want post %d", a.Event, a.AuditableType, a.AuditableID, post.ID)
		}
		if deref(a.URL) != "console" || a.IPAddress != nil || a.UserAgent != nil || a.UserID != nil || a.UserType != nil {
			t.Errorf("%s audit outside a request: url %v, ip %v, agent %v, user %v %v", a.Event, deref(a.URL), deref(a.IPAddress), deref(a.UserAgent), deref(a.UserType), deref(a.UserID))
		}
		if a.CreatedAt.IsZero() {
			t.Errorf("%s audit has no created_at", a.Event)
		}
	}
}

func TestTheTableKeepsThePHPPackagesColumns(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)

	type row struct {
		UserType      *string `db:"user_type"`
		UserID        *int64  `db:"user_id"`
		Event         string  `db:"event"`
		AuditableType string  `db:"auditable_type"`
		AuditableID   int64   `db:"auditable_id"`
		OldValues     *string `db:"old_values"`
		NewValues     *string `db:"new_values"`
		URL           *string `db:"url"`
		IPAddress     *string `db:"ip_address"`
		UserAgent     *string `db:"user_agent"`
		Tags          *string `db:"tags"`
	}
	stored, err := db.SelectOne[row](ctx, "select user_type, user_id, event, auditable_type, auditable_id, old_values, new_values, url, ip_address, user_agent, tags from audits")
	if err != nil {
		t.Fatal(err)
	}
	if deref(stored.OldValues) != "[]" {
		t.Errorf("old_values = %v, want [] as PHP stores an empty array", deref(stored.OldValues))
	}
	if !strings.Contains(deref(stored.NewValues).(string), `"title":"Hello"`) {
		t.Errorf("new_values = %v", deref(stored.NewValues))
	}
}

func TestUpdatesThatChangeNothingAreNotAudited(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"title": "Hello"})
	if err := model.Save(ctx, &post); err != nil {
		t.Fatal(err)
	}

	if found := audits(t, ctx, &post); len(found) != 1 {
		t.Fatalf("got %d audits, want only the created one", len(found))
	}
}

func TestExcludedAttributesAreLeftOut(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Exclude = []string{"secret", "votes"}
	})
	ctx := client.Context()

	post := Post{Title: "Hello", Secret: "s3cret", Votes: 1}
	create(t, ctx, &post)
	if got := audits(t, ctx, &post)[0].NewValues; got["secret"] != nil || got["votes"] != nil || got["title"] != "Hello" {
		t.Errorf("new values = %v, want no secret or votes", got)
	}

	// Updating only excluded attributes still records the update, with
	// empty values, as EmptyValues is on.
	update(t, ctx, &post, db.Values{"votes": 2})
	latest := audits(t, ctx, &post)[0]
	if latest.Event != "updated" || len(latest.OldValues) != 0 || len(latest.NewValues) != 0 {
		t.Errorf("latest audit = %s %v %v, want an empty update", latest.Event, latest.OldValues, latest.NewValues)
	}
}

func TestEmptyAuditsAreSkippedWithoutEmptyValues(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Exclude = []string{"votes"}
		cfg.EmptyValues = false
	})
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"votes": 2})
	if found := audits(t, ctx, &post); len(found) != 1 {
		t.Fatalf("got %d audits, want the update of an excluded column skipped", len(found))
	}

	// An allowed event is stored even when it's empty.
	client = newApp(t, func(cfg *auditing.Config) {
		cfg.Exclude = []string{"votes"}
		cfg.EmptyValues = false
		cfg.AllowedEmptyValues = []string{"updated"}
	})
	ctx = client.Context()
	post = Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"votes": 2})
	if found := audits(t, ctx, &post); len(found) != 2 {
		t.Fatalf("got %d audits, want the allowed empty update stored", len(found))
	}
}

func TestStrictModeLeavesOutHiddenAttributes(t *testing.T) {
	for _, strict := range []bool{false, true} {
		client := newApp(t, func(cfg *auditing.Config) { cfg.Strict = strict })
		ctx := client.Context()

		post := Post{Title: "Hello", Secret: "s3cret"}
		create(t, ctx, &post)
		_, audited := audits(t, ctx, &post)[0].NewValues["secret"]
		if audited == strict {
			t.Errorf("strict %v: secret audited = %v", strict, audited)
		}
	}
}

func TestTimestampsAreAuditedOnlyWhenAsked(t *testing.T) {
	for _, timestamps := range []bool{false, true} {
		client := newApp(t, func(cfg *auditing.Config) { cfg.Timestamps = timestamps })
		ctx := client.Context()

		post := Post{Title: "Hello"}
		create(t, ctx, &post)
		values := audits(t, ctx, &post)[0].NewValues
		_, created := values["created_at"]
		_, updated := values["updated_at"]
		if created != timestamps || updated != timestamps {
			t.Errorf("timestamps %v: created_at audited %v, updated_at audited %v", timestamps, created, updated)
		}
	}
}

func TestModelMethodsChangeHowItIsAudited(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Exclude = []string{"title"}
	})
	ctx := client.Context()

	article := Article{Title: "Go", Slug: "go", Card: "4111111111111111", Notes: "hi"}
	create(t, ctx, &article)

	created := audits(t, ctx, &article)[0]
	if created.Event != "article.created" || created.AuditableType != "news_article" {
		t.Errorf("event = %q, want the transformed article.created", created.Event)
	}
	want := auditing.Values{"title": "Go", "card": "##############11", "notes": "aGk="}
	got := maps.Clone(created.NewValues)
	if _, ok := got["updated_at"]; !ok {
		t.Errorf("new values = %v, want updated_at audited by AuditTimestamps", got)
	}
	delete(got, "updated_at")
	if !maps.Equal(got, want) {
		t.Errorf("new values = %v, want %v", got, want)
	}
	if tags := created.TagList(); !slices.Equal(tags, []string{"news", "go"}) {
		t.Errorf("tags = %v, want news, go", tags)
	}

	// Its events leave out deletes.
	if err := model.Delete(ctx, &article); err != nil {
		t.Fatal(err)
	}
	if found := audits(t, ctx, &article); len(found) != 1 {
		t.Errorf("got %d audits, want the delete not audited", len(found))
	}
}

func TestEventsDecideWhatIsAudited(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Events = []string{"del*"}
	})
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"title": "Bye"})
	if err := model.Delete(ctx, &post); err != nil {
		t.Fatal(err)
	}

	found := audits(t, ctx, &post)
	if len(found) != 1 || found[0].Event != "deleted" {
		t.Fatalf("audits = %v, want only deleted", found)
	}
}

func TestThresholdKeepsTheNewestAudits(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) { cfg.Threshold = 3 })
	ctx := client.Context()

	post, other := Post{Title: "v0"}, Post{Title: "other"}
	create(t, ctx, &post)
	create(t, ctx, &other)
	for _, title := range []string{"v1", "v2", "v3", "v4"} {
		update(t, ctx, &post, db.Values{"title": title})
	}

	found := audits(t, ctx, &post)
	var titles []any
	for _, a := range found {
		titles = append(titles, a.NewValues["title"])
	}
	if !slices.Equal(titles, []any{"v4", "v3", "v2"}) {
		t.Errorf("kept titles = %v, want v4, v3, v2", titles)
	}
	if len(audits(t, ctx, &other)) != 1 {
		t.Error("pruning one post deleted another post's audits")
	}

	// A model's own threshold replaces the setting.
	article := Article{Title: "a0"}
	create(t, ctx, &article)
	update(t, ctx, &article, db.Values{"title": "a1"})
	update(t, ctx, &article, db.Values{"title": "a2"})
	if found := audits(t, ctx, &article); len(found) != 2 || found[0].NewValues["title"] != "a2" {
		t.Errorf("article audits = %d, want the newest 2", len(found))
	}
}

func TestRequestsRecordTheUserURLIPAndUserAgent(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	user := User{Name: "Taylor"}
	create(t, auditing.Without(ctx), &user)

	// The post is created in a transaction, whose context isn't the request.
	client.ActingAs(&user).
		WithIP("203.0.113.7").
		WithHeader("User-Agent", "AuditBrowser/1.0").
		PostJSON("/api/posts?ref=mail", nil).
		AssertOK()

	stored, err := model.Query[auditing.Audit]().First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deref(stored.UserType) != "user" || deref(stored.UserID) != user.ID {
		t.Errorf("user = %v %v, want user %d", deref(stored.UserType), deref(stored.UserID), user.ID)
	}
	if url := deref(stored.URL); url == nil || !strings.HasSuffix(url.(string), "/api/posts?ref=mail") || !strings.HasPrefix(url.(string), "http") {
		t.Errorf("url = %v, want the full request URL", url)
	}
	if deref(stored.IPAddress) != "203.0.113.7" {
		t.Errorf("ip = %v, want 203.0.113.7", deref(stored.IPAddress))
	}
	if deref(stored.UserAgent) != "AuditBrowser/1.0" {
		t.Errorf("user agent = %v", deref(stored.UserAgent))
	}

	// A guest's change has request data but no user.
	post := Post{Title: "Hello"}
	create(t, auditing.Without(ctx), &post)
	client.WithHeader("User-Agent", "Guest/2").PutJSON("/api/posts/"+itoa(post.ID), nil).AssertOK()
	updated := audits(t, ctx, &post)[0]
	if updated.UserID != nil || updated.UserType != nil || deref(updated.UserAgent) != "Guest/2" {
		t.Errorf("guest update: user %v %v, agent %v", deref(updated.UserType), deref(updated.UserID), deref(updated.UserAgent))
	}
}

func TestCustomResolversReplaceTheDefaults(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.User = func(context.Context) *auditing.User { return &auditing.User{Type: "admin", ID: 42} }
		cfg.URL = func(context.Context) *string { return new("job://import") }
		cfg.IPAddress = func(context.Context) *string { return new("10.0.0.1") }
		cfg.UserAgent = func(context.Context) *string { return new("importer") }
	})
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	a := audits(t, ctx, &post)[0]
	if deref(a.UserType) != "admin" || deref(a.UserID) != int64(42) || deref(a.URL) != "job://import" || deref(a.IPAddress) != "10.0.0.1" || deref(a.UserAgent) != "importer" {
		t.Errorf("audit = %v %v %v %v %v", deref(a.UserType), deref(a.UserID), deref(a.URL), deref(a.IPAddress), deref(a.UserAgent))
	}
}

func TestAuthUserStoresTheUserModelsMorphName(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) { cfg.User = auditing.AuthUser[Article]() })
	ctx := client.Context()
	user := User{Name: "Taylor"}
	create(t, auditing.Without(ctx), &user)

	post := Post{Title: "Hello"}
	create(t, laravelUser(ctx, &user), &post)
	a := audits(t, ctx, &post)[0]
	if deref(a.UserType) != "news_article" || deref(a.UserID) != user.ID {
		t.Errorf("user = %v %v, want news_article %d", deref(a.UserType), deref(a.UserID), user.ID)
	}
}

func TestConsoleOffAuditsOnlyRequests(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) { cfg.Console = false })
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	if n := countAudits(t, ctx); n != 0 {
		t.Fatalf("got %d audits outside a request, want none", n)
	}

	client.PutJSON("/api/posts/"+itoa(post.ID), nil).AssertOK()
	if found := audits(t, ctx, &post); len(found) != 1 || found[0].Event != "updated" {
		t.Errorf("audits = %v, want the request's update", found)
	}
}

func TestAuditingCanBeTurnedOff(t *testing.T) {
	t.Run("Without", func(t *testing.T) {
		client := newApp(t)
		ctx := client.Context()
		create(t, auditing.Without(ctx), &Post{Title: "Hello"})
		create(t, auditing.Without(ctx), &Article{Title: "Hello"})
		if n := countAudits(t, ctx); n != 0 {
			t.Errorf("got %d audits, want none", n)
		}
	})

	t.Run("WithoutModel", func(t *testing.T) {
		client := newApp(t)
		ctx := auditing.WithoutModel[Note](auditing.WithoutModel[Post](client.Context()))
		create(t, ctx, &Post{Title: "Hello"})
		create(t, ctx, &Note{Text: "Hello", RemindAt: time.Now()})
		article := Article{Title: "Hello"}
		create(t, ctx, &article)
		if n := countAudits(t, ctx); n != 1 || len(audits(t, ctx, &article)) != 1 {
			t.Errorf("got %d audits, want only the article's", n)
		}
		create(t, auditing.Without(ctx), &Article{Title: "Again"})
		if n := countAudits(t, ctx); n != 1 {
			t.Errorf("got %d audits, want Without to stop the article too", n)
		}
	})

	t.Run("WithoutModelKeepsWithout", func(t *testing.T) {
		client := newApp(t)
		ctx := auditing.WithoutModel[Note](auditing.Without(client.Context()))
		create(t, ctx, &Post{Title: "Hello"})
		if n := countAudits(t, ctx); n != 0 {
			t.Errorf("got %d audits, want none", n)
		}
	})

	t.Run("Disable", func(t *testing.T) {
		client := newApp(t)
		ctx := client.Context()
		auditor := auditing.From(ctx)
		auditor.Disable()
		if !auditor.Disabled() {
			t.Error("Disabled() = false after Disable")
		}
		create(t, ctx, &Post{Title: "Hello"})
		auditor.Enable()
		create(t, ctx, &Post{Title: "Again"})
		if n := countAudits(t, ctx); n != 1 {
			t.Errorf("got %d audits, want only the one after Enable", n)
		}
	})

	t.Run("Enabled", func(t *testing.T) {
		client := newApp(t, func(cfg *auditing.Config) { cfg.Enabled = false })
		ctx := client.Context()
		create(t, ctx, &Post{Title: "Hello"})
		if n := countAudits(t, ctx); n != 0 {
			t.Errorf("got %d audits, want none", n)
		}
		if err := auditing.Record(ctx, &Post{ID: 1}, "published", nil, nil); err != nil || countAudits(t, ctx) != 0 {
			t.Errorf("Record with auditing off: %v, %d audits", err, countAudits(t, ctx))
		}
	})

	t.Run("Environment", func(t *testing.T) {
		client := newAppWith(t, auditing.New(withModels), laraveltest.Env(map[string]string{"AUDITING_ENABLED": "false"}))
		ctx := client.Context()
		create(t, ctx, &Post{Title: "Hello"})
		if n := countAudits(t, ctx); n != 0 {
			t.Errorf("got %d audits, want none", n)
		}
	})

	t.Run("Muted", func(t *testing.T) {
		client := newApp(t)
		ctx := client.Context()
		create(t, event.Muted(ctx), &Post{Title: "Hello"})
		if n := countAudits(t, ctx); n != 0 {
			t.Errorf("got %d audits, want none", n)
		}
	})
}

func TestAuditsRollBackWithTheirWrite(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	failed := errors.New("failed")
	err := db.Transaction(ctx, func(ctx context.Context) error {
		create(t, ctx, &Post{Title: "Hello"})
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if n := countAudits(t, ctx); n != 0 {
		t.Errorf("got %d audits, want the rolled back one gone", n)
	}
}

func TestRecordStoresCustomEvents(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()

	article := Article{Title: "Go", Card: "4111"}
	create(t, auditing.Without(ctx), &article)
	if err := auditing.Record(ctx, &article, "published", map[string]any{"card": "4111"}, map[string]any{"card": "4242"}); err != nil {
		t.Fatal(err)
	}

	a := audits(t, ctx, &article)[0]
	if a.Event != "article.published" {
		t.Errorf("event = %q, want the custom event, transformed", a.Event)
	}
	if a.OldValues["card"] != "4111" || a.NewValues["card"] != "4242" {
		t.Errorf("values = %v %v, want them as passed, not redacted", a.OldValues, a.NewValues)
	}
	if deref(a.Tags) != "news" {
		t.Errorf("tags = %v, want news", deref(a.Tags))
	}

	if err := auditing.Record(auditing.WithoutModel[Article](ctx), &article, "published", nil, nil); err != nil || len(audits(t, ctx, &article)) != 1 {
		t.Errorf("Record without the model: %v", err)
	}
}

func TestAuditedIsDispatchedForEachAudit(t *testing.T) {
	var audited []auditing.Audit
	listen := laraveltest.OptionFunc(func(t testing.TB, options *laravel.Options) {
		options.Listeners = append(options.Listeners, laravel.Listen(func(ctx context.Context, e auditing.Audited) error {
			audited = append(audited, e.Audit)
			return nil
		}))
	})
	client := newAppWith(t, auditing.New(withModels), listen)
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	update(t, ctx, &post, db.Values{"title": "Bye"})

	if len(audited) != 2 || audited[0].Event != "created" || audited[1].Event != "updated" || audited[0].ID == 0 || audited[1].AuditableID != post.ID {
		t.Errorf("Audited events = %+v, want created then updated, stored", audited)
	}
}

func TestQueuedAuditsResolveTheRequestWhenTheyAreDispatched(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) {
		cfg.Queue = auditing.Queue{Enabled: true, Queue: "audits", Delay: time.Minute}
		cfg.Threshold = 1
	})
	pushed := queuetest.New(client)
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	if n := countAudits(t, ctx); n != 0 {
		t.Fatalf("got %d audits before the job ran", n)
	}

	pushed.AssertPushed(func(job queuetest.Job[auditing.WriteAudit]) bool {
		a := job.Job.Audit
		return job.Queue == "audits" && job.Delay == time.Minute && a.Event == "created" && a.AuditableID == post.ID &&
			deref(a.URL) == "console" && a.NewValues["title"] == "Hello" && job.Job.Threshold == 1
	})

	job := pushed.Pushed[auditing.WriteAudit]()[0].Job
	for range 2 {
		if err := job.Handle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if found := audits(t, ctx, &post); len(found) != 1 || found[0].NewValues["title"] != "Hello" {
		t.Errorf("audits = %v, want the job's audit, pruned to the threshold", found)
	}
}

func TestQueuedAuditsRunOnTheSyncQueue(t *testing.T) {
	client := newApp(t, func(cfg *auditing.Config) { cfg.Queue.Enabled = true })
	ctx := client.Context()

	post := Post{Title: "Hello"}
	create(t, ctx, &post)
	if found := audits(t, ctx, &post); len(found) != 1 || found[0].NewValues["title"] != "Hello" {
		t.Errorf("audits = %v, want the job to write the audit", found)
	}
}

func TestQueueSettingsComeFromTheEnvironment(t *testing.T) {
	client := newAppWith(t, auditing.New(withModels), laraveltest.Env(map[string]string{
		"AUDITING_QUEUE":              "true",
		"AUDITING_QUEUE_CONNECTION":   "sync",
		"AUDITING_QUEUE_NAME":         "audits",
		"AUDITING_QUEUE_DELAY":        "30",
		"AUDITING_THRESHOLD":          "5",
		"AUDITING_EXCLUDE":            "secret,votes",
		"AUDITING_STRICT":             "false",
		"AUDITING_TIMESTAMPS":         "true",
		"AUDITING_EMPTY_VALUES":       "false",
		"AUDITING_CONSOLE":            "false",
		"AUDITING_ALLOW_ARRAY_VALUES": "true",
	}))
	cfg := auditing.From(client.Context()).Config()
	want := auditing.Queue{Enabled: true, Connection: "sync", Queue: "audits", Delay: 30 * time.Second}
	if got := cfg.Queue; got.Enabled != want.Enabled || got.Connection != want.Connection || got.Queue != want.Queue || got.Delay != want.Delay {
		t.Errorf("queue = %+v, want %+v", cfg.Queue, want)
	}
	if cfg.Threshold != 5 || !slices.Equal(cfg.Exclude, []string{"secret", "votes"}) || cfg.Strict || !cfg.Timestamps || cfg.EmptyValues || cfg.Console || !cfg.AllowArrayValues || !cfg.Enabled {
		t.Errorf("config = %+v", cfg)
	}
	if !slices.Equal(cfg.Events, auditing.DefaultEvents) {
		t.Errorf("events = %v, want the defaults", cfg.Events)
	}
}

func TestRegisterRefusesBadSettings(t *testing.T) {
	for name, configure := range map[string]func(cfg *auditing.Config){
		"a string key":         func(cfg *auditing.Config) { cfg.Models = []auditing.Auditable{auditing.Model[Token]()} },
		"a model twice":        func(cfg *auditing.Config) { cfg.Models = append(cfg.Models, auditing.Model[Post]()) },
		"a negative threshold": func(cfg *auditing.Config) { cfg.Threshold = -1 },
		"a negative delay":     func(cfg *auditing.Config) { cfg.Queue.Delay = -time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			pkg := auditing.New(withModels, configure)
			_, err := laravel.New(laravel.Options{
				Config:   laraveltest.Config(),
				Env:      config.NewEnv(nil),
				Drivers:  []db.Driver{sqlite.Driver},
				Packages: []laravel.Package{pkg},
			})
			if err == nil {
				t.Fatal("the application started")
			}
			if !strings.Contains(err.Error(), "auditing:") {
				t.Errorf("error = %v, want the package's", err)
			}
		})
	}
}

func TestResolversReadARequestThatIsTheContext(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://example.com/posts?page=2", nil)
	request.Header.Set("User-Agent", "Direct/1")
	r := web.NewRequest(request)

	if url := deref(auditing.ResolveURL(r)); url != "https://example.com/posts?page=2" {
		t.Errorf("url = %v", url)
	}
	if agent := deref(auditing.ResolveUserAgent(r)); agent != "Direct/1" {
		t.Errorf("user agent = %v", agent)
	}
	if ip := auditing.ResolveIPAddress(r); ip == nil {
		t.Error("no IP address for a request")
	}
	ctx := context.Background()
	if deref(auditing.ResolveURL(ctx)) != "console" || auditing.ResolveIPAddress(ctx) != nil || auditing.ResolveUserAgent(ctx) != nil {
		t.Error("a context without a request resolved request data")
	}
}

func TestAnExistingAuditsTableIsKept(t *testing.T) {
	if !onSQLite() {
		t.Skip("the PHP table is created with SQLite's SQL, in a fresh database")
	}
	// A table that a PHP application migrated, with a column of its own.
	phpTable := laraveltest.OptionFunc(func(t testing.TB, options *laravel.Options) {
		options.Migrations = append(options.Migrations, db.Migration{Name: "2020_01_01_000000_create_audits_table", Run: func(ctx context.Context) error {
			_, err := db.Exec(ctx, `create table audits (id integer primary key autoincrement, user_type varchar, user_id integer,
				event varchar not null, auditable_type varchar not null, auditable_id integer not null, old_values text, new_values text,
				url text, ip_address varchar, user_agent varchar, tags varchar, created_at datetime, updated_at datetime, tenant varchar)`)
			return err
		}})
	})
	client := newAppWith(t, auditing.New(withModels), phpTable)
	ctx := client.Context()

	create(t, ctx, &Post{Title: "Hello"})
	client.AssertDatabaseHas("audits", db.Values{"event": "created", "tenant": nil})
}
