package auditing_test

import (
	"cmp"
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	auditing "github.com/orhan17/laravel-auditing-go"
)

// User is the user model that makes changes in requests.
type User struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Password  string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// AuthIdentifier, AuthPassword and AuthRememberToken implement auth.Authenticatable.
func (u User) AuthIdentifier() string { return strconv.FormatInt(u.ID, 10) }
func (u User) AuthPassword() string   { return u.Password }
func (u User) AuthRememberToken() string {
	return ""
}

// Post is the audited model with no options of its own.
type Post struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Body        *string    `json:"body"`
	Votes       int        `json:"votes"`
	Secret      string     `json:"-"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// Article changes every option with its own methods.
type Article struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Slug      string    `json:"slug"`
	Card      string    `json:"card"`
	Notes     string    `json:"notes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (*Article) AuditInclude() []string { return []string{"title", "card", "notes", "updated_at"} }
func (*Article) AuditExclude() []string { return []string{"slug"} }
func (*Article) AuditEvents() []string  { return []string{"creat*", "updated"} }
func (*Article) AuditStrict() bool      { return true }
func (*Article) AuditTimestamps() bool  { return true }
func (*Article) AuditThreshold() int    { return 2 }
func (a *Article) AuditTags() []string  { return []string{"news", a.Slug} }

func (*Article) AuditModifiers() map[string]auditing.Modifier {
	return map[string]auditing.Modifier{"card": auditing.LeftRedactor{}, "notes": auditing.Base64Encoder{}}
}

func (*Article) MorphName() string { return "news_article" }

func (*Article) TransformAudit(a *auditing.Audit) {
	a.Event = "article." + a.Event
}

// Note encodes one attribute, so it may transition.
type Note struct {
	ID        int64     `json:"id"`
	Text      string    `json:"text"`
	Pinned    bool      `json:"pinned"`
	RemindAt  time.Time `json:"remind_at"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (*Note) AuditModifiers() map[string]auditing.Modifier {
	return map[string]auditing.Modifier{"text": auditing.Base64Encoder{}}
}

// Token has a key that audits can't refer to.
type Token struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func createTables(ctx context.Context) error {
	if err := schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.String("password")
		table.Timestamps()
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "posts", func(table *schema.Blueprint) {
		table.ID()
		table.String("title")
		table.Text("body").Nullable()
		table.Integer("votes")
		table.String("secret")
		table.Timestamp("published_at").Nullable()
		table.Timestamps()
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "articles", func(table *schema.Blueprint) {
		table.ID()
		table.String("title")
		table.String("slug")
		table.String("card")
		table.String("notes")
		table.Timestamps()
	}); err != nil {
		return err
	}

	return schema.Create(ctx, "notes", func(table *schema.Blueprint) {
		table.ID()
		table.String("text")
		table.Boolean("pinned")
		table.Timestamp("remind_at")
		table.Timestamps()
	})
}

// storePost creates a post in a transaction, so the audit reads the
// request from a context derived from it.
func storePost(r *web.Request) *web.Response {
	post := Post{Title: "From a request"}
	err := db.Transaction(r, func(ctx context.Context) error {
		return model.Create(ctx, &post)
	})
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}

// renamePost updates a post directly with the request.
func renamePost(r *web.Request) *web.Response {
	post, err := model.FromRoute[Post](r, "post")
	if err != nil {
		return web.Fail(err)
	}
	if err := model.Update(r, &post, db.Values{"title": "Renamed"}); err != nil {
		return web.Fail(err)
	}

	return web.JSON(post)
}

// withModels audits every test model.
func withModels(cfg *auditing.Config) {
	cfg.Models = []auditing.Auditable{
		auditing.Model[Post](),
		auditing.Model[Article](),
		auditing.Model[Note](),
	}
}

// newApp builds an application with the package and the test models'
// tables. Each configure function changes the package's settings after
// withModels.
func newApp(t testing.TB, configure ...func(cfg *auditing.Config)) *laraveltest.Client {
	t.Helper()

	return newAppWith(t, auditing.New(append([]func(cfg *auditing.Config){withModels}, configure...)...))
}

func newAppWith(t testing.TB, pkg *auditing.Auditor, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{"DATABASE_URL": testDatabaseURL()}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
		Packages:   []laravel.Package{pkg},
		Migrations: []db.Migration{{Name: "0001_01_01_000000_create_tables", Run: createTables}},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Post("/posts", storePost)
				route.Put("/posts/{post}", renamePost)
			},
		},
	}, with...)
}

// testDatabaseURL returns the database the tests run on: the server that
// AUDITING_TEST_DATABASE_URL names, such as PostgreSQL or MySQL, which
// enforce column lengths and types that SQLite doesn't, or else SQLite.
func testDatabaseURL() string {
	return cmp.Or(os.Getenv("AUDITING_TEST_DATABASE_URL"), "sqlite::memory:")
}

// onSQLite reports whether the tests run on SQLite.
func onSQLite() bool {
	return os.Getenv("AUDITING_TEST_DATABASE_URL") == ""
}

// create stores m with ctx, failing the test on an error.
func create[M any](t testing.TB, ctx context.Context, m *M) {
	t.Helper()

	if err := model.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
}

// update writes values to m with ctx, failing the test on an error.
func update[M any](t testing.TB, ctx context.Context, m *M, values db.Values) {
	t.Helper()

	if err := model.Update(ctx, m, values); err != nil {
		t.Fatal(err)
	}
}

// audits returns m's audits, newest first.
func audits[M any](t testing.TB, ctx context.Context, m *M) []auditing.Audit {
	t.Helper()

	found, err := auditing.Audits(ctx, m)
	if err != nil {
		t.Fatal(err)
	}

	return found
}

// countAudits returns how many audits the table holds.
func countAudits(t testing.TB, ctx context.Context) int {
	t.Helper()

	count, err := model.Query[auditing.Audit]().Count(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return count
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}

	return *p
}

// laravelUser logs user in on ctx, as a queued job or a test does.
func laravelUser(ctx context.Context, user *User) context.Context {
	return auth.WithUser(ctx, user)
}

func itoa(id int64) string {
	return strconv.FormatInt(id, 10)
}
