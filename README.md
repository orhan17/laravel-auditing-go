# Auditing for Laravel Go

A port of [owen-it/laravel-auditing](https://github.com/owen-it/laravel-auditing) to [Laravel Go](https://laravel.com/go): record who created, updated or deleted your models, from where, and what changed.

- An `audits` table with the same columns as the PHP package, so both can share one database (see [Sharing the table with PHP](#sharing-the-table-with-php))
- Automatic audits of `created`, `updated` and `deleted` through Laravel Go's model events, which commit or roll back with the change inside `db.Transaction`
- The user, URL, IP address and user agent of the request, and `console` outside one
- Per-model included and excluded attributes, global exclusions, strict mode for hidden attributes, and redactors or encoders for sensitive values
- Tags, custom events, a per-model threshold that prunes old audits, and skipping updates that change nothing
- Reading a model's audits and their old and new values, and moving a model back to an audited state
- Turning auditing off for a context, a model type or the whole application, and writing audits from a queue

> **Status:** early release (`v0.x`). The API may change before `v1.0.0`; breaking changes will be listed in the release notes.

## Installation

```shell
go get github.com/orhan17/laravel-auditing-go
```

List the package in `bootstrap/app.go` with the models to audit:

```go
import auditing "github.com/orhan17/laravel-auditing-go"

Packages: []laravel.Package{
	auditing.New(func(cfg *auditing.Config) {
		cfg.Models = []auditing.Auditable{
			auditing.Model[models.Post](),
			auditing.Model[models.User](),
		}
	}),
},
```

The package registers the migration of the `audits` table, so `laravel migrate` creates it. If a PHP application already created the table, the migration keeps it.

## Recording changes

Every `model.Create`, `model.Update`, `model.Save`, `model.Increment` and `model.Delete` of a listed model now writes an audit:

```go
post := models.Post{Title: "Hello"}
model.Create(r, &post)                                  // created: new {id, title, ...}
model.Update(r, &post, db.Values{"title": "Hello Go"})  // updated: old {title: Hello}, new {title: Hello Go}
model.Delete(r, &post)                                  // deleted: old {id, title, ...}
```

An update that changes nothing, including a `model.Save` that only refreshes `updated_at`, writes no audit. Query writes such as `model.Query[Post]().Update(...)`, `model.InsertMany` and `model.Upsert` dispatch no model events, so they aren't audited, as in Laravel.

The audit is written while the model event is dispatched, after the change. After each audit is stored, the package dispatches an `auditing.Audited` event.

### Transactions

Inside `db.Transaction`, the audit commits or rolls back with the change. A plain `model.Create`, `model.Update` or `model.Delete` runs no transaction, unless the model has a `Creating`, `Updating` or `Deleting` hook: the change is saved first, and if the audit then fails to store (a lost connection, a full disk), the change stays without an audit and the write returns the error. Where every change must have its audit, write in a transaction:

```go
err := db.Transaction(ctx, func(ctx context.Context) error {
	return model.Update(ctx, &post, db.Values{"title": "Hello Go"})
})
```

The package cuts the request data to the table's columns, so a client can't fail a write with a long `User-Agent`: the user agent is cut to 1023 characters, the tags to 255, and an IP address that doesn't parse is stored as `NULL`.

### Load the model first

The old values of an update, and the values of a delete, come from the struct you pass, as Laravel Go has them. Eloquent always loads a model before it saves or deletes it, but Laravel Go lets you write with a partial struct, such as `model.Update(ctx, &Post{ID: 1}, values)`. The audit would then record the struct's zero values as the old ones. Load the model with `model.Find` or `model.FromRoute` before you update or delete it.

### Who and where

During a request, each audit stores the logged-in user (`user_type` and `user_id`), the full URL, the client's IP address (behind your trusted proxies) and the `User-Agent` header. The package adds a global middleware that keeps them in the request's context, so audits written in a transaction or in code that only gets a `context.Context` still have them. Outside a request, such as in a command, a queued job or a test, `url` is `console` and the rest is `NULL`.

The user's type is `user` by default, the morph name of a `User` model. If your user model has another name, or you want other values, replace a resolver:

```go
auditing.New(func(cfg *auditing.Config) {
	cfg.User = auditing.AuthUser[models.Admin]()
	cfg.UserAgent = func(ctx context.Context) *string { return nil }
})
```

### Configuring a model

A model's pointer may implement any of these methods, which play the part of the PHP trait's properties:

```go
func (*User) AuditExclude() []string { return []string{"password", "remember_token"} }

func (*User) AuditModifiers() map[string]auditing.Modifier {
	return map[string]auditing.Modifier{"phone": auditing.LeftRedactor{}}
}

func (u *User) AuditTags() []string { return []string{"team:" + u.Team} }
```

| Method | Changes |
| --- | --- |
| `AuditInclude() []string` | Audits only these attributes |
| `AuditExclude() []string` | Never audits these; replaces `Config.Exclude` |
| `AuditEvents() []string` | The events to audit, like `[]string{"created", "deleted"}`; `*` is a wildcard |
| `AuditStrict() bool` | Leaves out attributes hidden with `json:"-"` |
| `AuditTimestamps() bool` | Audits `created_at` and `updated_at` |
| `AuditThreshold() int` | How many audits each row keeps |
| `AuditTags() []string` | Tags stored with each audit |
| `AuditModifiers() map[string]auditing.Modifier` | Changes values before they're stored |
| `TransformAudit(a *auditing.Audit)` | Changes the audit before it's stored |

`auditing.LeftRedactor` and `auditing.RightRedactor` keep only the last or first tenth of a value (`##############11`). `auditing.Base64Encoder` stores values base64-encoded and decodes them again. A `crypt.Encrypted` column is never audited, so a secret can't reach the audits table in plain text.

Slices and maps aren't audited unless `AllowArrayValues` is on. Database types such as `db.JSON` store their database value.

### Custom events

Record any other event, such as a restore or a change to a relationship, with your own values:

```go
err := auditing.Record(ctx, &post, "published",
	map[string]any{"published_at": nil},
	map[string]any{"published_at": now},
)
```

## Reading audits

```go
audits, err := auditing.Audits(ctx, &post) // newest first

for _, a := range audits {
	fmt.Println(a.Event)               // updated
	fmt.Println(a.Modified())          // map[title:map[new:Hello Go old:Hello]]
	fmt.Println(a.Metadata())          // audit_id, audit_event, audit_url, user_id, ...
	fmt.Println(a.TagList())           // [team:core]
	fmt.Println(a.OldValues["title"])  // Hello
}
```

`auditing.Query(&post)` returns a `*model.Builder[auditing.Audit]` to filter further, such as `WhereEq("event", "deleted")`. Whole numbers read back as `int64` and times as RFC 3339 text.

To move a model back to an audited state, ask for the values and write them:

```go
values, err := auditing.Transition(&post, audit, true) // true: the state before the change
if err != nil {
	return err
}
err = model.Update(ctx, &post, values)
```

`Transition` checks that the audit belongs to the model, that its attributes are the model's columns, and that no modifier lost the values (a redactor). It reads times as RFC 3339 text, as this package writes them, and as `2024-01-01 10:00:00`, as the PHP package does, in UTC.

## Sharing the table with PHP

The table has the PHP package's columns, and both packages read each other's values. Each audit also names its model in `auditable_type` and the user's in `user_type`. Laravel Go names a `Post` model `post`, while a PHP application without a morph map stores its class, `App\Models\Post`. Make the names match on one side:

- In Go, give each audited model and the user model a `MorphName` method that returns the PHP class, and resolve the user with it:

  ```go
  func (*Post) MorphName() string { return `App\Models\Post` }
  func (*User) MorphName() string { return `App\Models\User` }

  auditing.New(func(cfg *auditing.Config) {
  	cfg.User = auditing.AuthUser[models.User]()
  })
  ```

- Or in PHP, map the Go names to the classes with `Relation::enforceMorphMap(['post' => Post::class, 'user' => User::class])`.

## Turning auditing off

```go
// Nothing written with ctx is audited, as with withoutAuditing.
model.CreateMany(auditing.Without(ctx), posts)

// Only posts aren't audited.
model.Update(auditing.WithoutModel[models.Post](ctx), &post, values)

// The whole application, until Enable.
auditing.From(ctx).Disable()
```

Writes with `event.Muted(ctx)` dispatch no model events, so they aren't audited either. `AUDITING_ENABLED=false` registers no listeners at all.

## Queued audits

With `AUDITING_QUEUE=true`, the audit is written by an `auditing.WriteAudit` job on the queue connection and queue you choose. The user and request data are resolved when the change happens, so the job stores them as they were. Inside a transaction, the job is pushed once it commits.

`Config.Queue.Middleware` wraps each of these jobs. With [laravel-tenancy-go](https://github.com/orhan17/laravel-tenancy-go) and a database for each tenant, add `tenancy.Job`, so a tenant's audit is written to the tenant's database, and add `migrations.All` from this package to the tenants' migrations:

```go
auditing.New(func(cfg *auditing.Config) {
	cfg.Queue.Middleware = []queue.Middleware{tenancy.Job}
})
```

## Testing

Each test application starts with an empty `audits` table when it uses `laraveltest.RefreshDatabase`. Writes outside requests are audited, with `url` set to `console`, so you can assert on them directly:

```go
post := client.Create(factories.Post)

client.ActingAs(&user).PutJSON(fmt.Sprintf("/api/posts/%d", post.ID), map[string]any{"title": "New"}).AssertOK()

audits, _ := auditing.Audits(client.Context(), &post)
// audits[0].Event == "updated", *audits[0].UserID == user.ID
```

To keep audits out of a test's setup, create its rows with `auditing.Without(client.Context())`.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `AUDITING_ENABLED` | `true` | Audit at all |
| `AUDITING_CONSOLE` | `true` | Audit writes outside an HTTP request (commands, jobs, tests) |
| `AUDITING_STRICT` | `true` | Leave out attributes hidden with `json:"-"`, such as password hashes |
| `AUDITING_TIMESTAMPS` | `false` | Audit `created_at` and `updated_at` |
| `AUDITING_THRESHOLD` | `0` | Audits kept per model row; `0` keeps all |
| `AUDITING_EXCLUDE` | | Attributes no model audits, separated by commas |
| `AUDITING_EMPTY_VALUES` | `true` | Store audits whose old and new values are empty |
| `AUDITING_ALLOW_ARRAY_VALUES` | `false` | Audit slice and map attributes |
| `AUDITING_QUEUE` | `false` | Write audits from a queued job |
| `AUDITING_QUEUE_CONNECTION` | | The queue connection, or the default one |
| `AUDITING_QUEUE_NAME` | | The queue, or the connection's default |
| `AUDITING_QUEUE_DELAY` | `0` | Seconds each job waits |

`auditing.New` takes functions that change the `auditing.Config` read from these variables, including `Models`, `Events`, `AllowedEmptyValues` and the `User`, `URL`, `IPAddress` and `UserAgent` resolvers.

## Differences from the Laravel package

- **Listing models:** models are listed in `Config.Models` instead of using a trait, and their options are methods instead of properties.
- **Restored and retrieved:** Laravel Go has no soft deletes and no `retrieved` event, so these aren't audited automatically. Record a restore with `auditing.Record`. `AllowedEmptyValues` is empty by default instead of `["retrieved"]`.
- **Console:** writes outside a request are audited by default, since one Go binary serves requests, runs jobs and runs commands; the PHP package's `console` option is off by default. The URL is `console` rather than the command line, and the IP address and user agent are `NULL` rather than `127.0.0.1` and `Symfony`.
- **Updates:** a `model.Save` that changes only `updated_at` writes no audit, as Eloquent fires no `updated` event for a model that didn't change.
- **Strict mode:** on by default, where the PHP package's `strict` is off, because a Go model hides its password hash and tokens with `json:"-"`, Go's counterpart of `$hidden`. There is no `$visible`.
- **Keys:** audited models and users need integer keys, as `auditable_id` and `user_id` are big integer columns in the PHP migration.
- **Turning off:** per context (`Without`, `WithoutModel`) or per application (`Disable`) instead of static flags on the model class.
- **Not ported:** custom audit drivers, a custom `Audit` model, the table, connection and `user.morph_prefix` settings, user guards, extra resolver columns (use `TransformAudit`), the cancelable `Auditing` and `DispatchingAudit` events, pivot audits (`auditAttach`, `auditSync` and the like; use `auditing.Record`), the `user` and `auditable` relations of an audit, attribute casts in `getModified`, and the Artisan commands.
- **Redactors** count characters, not bytes, so they don't cut a multi-byte character in half.

## Contributing

Contributions are welcome, from bug reports to the features of the Laravel package that aren't ported yet. If you use the package and miss something, open an issue or send a pull request. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to run the checks.

## License

MIT. See [LICENSE.md](LICENSE.md).
