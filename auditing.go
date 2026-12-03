// Package auditing is a port of owen-it/laravel-auditing to Laravel Go: it
// records who created, updated or deleted a model, from which URL, IP address
// and user agent, and which attributes changed, in an audits table.
//
// List the models to audit in [Config.Models]. The package listens for their
// model.Created, model.Updated and model.Deleted events and writes one row per
// write while the event is dispatched, so inside db.Transaction the audit
// commits or rolls back with the write.
package auditing

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/queue"

	"github.com/orhan17/laravel-auditing-go/migrations"
)

// Config is the package's settings. Register fills it from the environment,
// then applies the functions passed to [New].
type Config struct {
	// Enabled turns auditing on. AUDITING_ENABLED sets it, and it is on
	// unless set. When it is off, the package registers no listeners.
	Enabled bool
	// Console audits writes made outside an HTTP request, such as in
	// commands, queued jobs and tests. AUDITING_CONSOLE sets it, and it is on
	// unless set.
	Console bool
	// Events are the model events to audit, unless a model's AuditEvents
	// method names its own. A name may hold * as a wildcard. Laravel Go
	// models have created, updated and deleted events; other names, like
	// restored, are recorded with [Record].
	Events []string
	// Strict leaves out the attributes that a model hides from JSON with
	// json:"-", such as a password hash. AUDITING_STRICT sets it, and it is
	// on unless set.
	Strict bool
	// Timestamps audits the created_at and updated_at columns.
	// AUDITING_TIMESTAMPS sets it.
	Timestamps bool
	// Threshold is how many audits each model row keeps: after each audit,
	// older ones are deleted. Zero keeps them all. AUDITING_THRESHOLD sets
	// it.
	Threshold int
	// Exclude are attributes no model audits, unless the model's
	// AuditExclude method names its own list, which replaces this one.
	// AUDITING_EXCLUDE sets it, separated by commas.
	Exclude []string
	// EmptyValues stores audits whose old and new values are both empty,
	// such as an update of only excluded attributes. AUDITING_EMPTY_VALUES
	// sets it, and it is on unless set.
	EmptyValues bool
	// AllowedEmptyValues are events stored even when they are empty and
	// EmptyValues is off.
	AllowedEmptyValues []string
	// AllowArrayValues audits slice, array and map attributes. Without it
	// they are left out, as they may be large. AUDITING_ALLOW_ARRAY_VALUES
	// sets it.
	AllowArrayValues bool
	// User resolves the user that made the change. It is
	// AuthUser("user"), the logged-in user, unless set.
	User UserResolver
	// URL, IPAddress and UserAgent resolve the request data stored with each
	// audit. They are [ResolveURL], [ResolveIPAddress] and
	// [ResolveUserAgent] unless set.
	URL, IPAddress, UserAgent Resolver
	// Queue writes audits from a queued job instead of during the write.
	Queue Queue
	// Models are the models to audit, each added with [Model].
	Models []Auditable
}

// Queue is where queued audits go.
type Queue struct {
	// Enabled queues audits. AUDITING_QUEUE sets it.
	Enabled bool
	// Connection is the queue connection, or "" for the default one.
	// AUDITING_QUEUE_CONNECTION sets it.
	Connection string
	// Queue is the queue's name, or "" for the connection's default.
	// AUDITING_QUEUE_NAME sets it.
	Queue string
	// Delay is how long each job waits before it runs.
	// AUDITING_QUEUE_DELAY sets it in seconds.
	Delay time.Duration
	// Middleware wraps each job that writes an audit, such as
	// tenancy.Job, which writes a tenant's audit to the tenant's database.
	Middleware []queue.Middleware
}

// DefaultEvents are the events the PHP package audits by default.
var DefaultEvents = []string{"created", "updated", "deleted", "restored"}

// Auditor is the package. Install it with laravel.Options.Packages.
type Auditor struct {
	configure []func(cfg *Config)
	cfg       Config
	disabled  atomic.Bool
}

// New returns the package. Each configure function changes the settings that
// Register read from the environment.
func New(configure ...func(cfg *Config)) *Auditor {
	return &Auditor{configure: configure}
}

// Register reads the configuration and registers the audits migration, the
// middleware that captures request data, the job that writes queued audits,
// and a listener for each event of each audited model.
func (a *Auditor) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{
		Enabled:          env.Bool("AUDITING_ENABLED", true),
		Console:          env.Bool("AUDITING_CONSOLE", true),
		Events:           slices.Clone(DefaultEvents),
		Strict:           env.Bool("AUDITING_STRICT", true),
		Timestamps:       env.Bool("AUDITING_TIMESTAMPS", false),
		Threshold:        env.Int("AUDITING_THRESHOLD", 0),
		Exclude:          env.List("AUDITING_EXCLUDE"),
		EmptyValues:      env.Bool("AUDITING_EMPTY_VALUES", true),
		AllowArrayValues: env.Bool("AUDITING_ALLOW_ARRAY_VALUES", false),
		Queue: Queue{
			Enabled:    env.Bool("AUDITING_QUEUE", false),
			Connection: env.String("AUDITING_QUEUE_CONNECTION", ""),
			Queue:      env.String("AUDITING_QUEUE_NAME", ""),
			Delay:      time.Duration(env.Int("AUDITING_QUEUE_DELAY", 0)) * time.Second,
		},
	}
	for _, change := range a.configure {
		change(&cfg)
	}
	if cfg.User == nil {
		cfg.User = authUser("user")
	}
	if cfg.URL == nil {
		cfg.URL = ResolveURL
	}
	if cfg.IPAddress == nil {
		cfg.IPAddress = ResolveIPAddress
	}
	if cfg.UserAgent == nil {
		cfg.UserAgent = ResolveUserAgent
	}
	if cfg.Threshold < 0 {
		return fmt.Errorf("auditing: Threshold is %d, but it must be 0 or more", cfg.Threshold)
	}
	if cfg.Queue.Delay < 0 {
		return fmt.Errorf("auditing: Queue.Delay is %s, but it must be 0 or more", cfg.Queue.Delay)
	}

	seen := map[string]bool{}
	for _, m := range cfg.Models {
		if err := m.check(); err != nil {
			return err
		}
		name := m.typeName()
		if seen[name] {
			return fmt.Errorf("auditing: Config.Models lists %s twice", name)
		}
		seen[name] = true
	}
	a.cfg = cfg

	app.Services(a)
	app.Migrations(migrations.All...)
	// Auditing that is off needs no listeners. Record still checks the
	// setting, as it isn't called by one.
	if !cfg.Enabled {
		return nil
	}

	app.Middleware(func(m *laravel.Middleware) {
		m.Global.Append(CaptureRequest{})
	})
	app.Jobs(WriteAudit{})
	for _, m := range cfg.Models {
		app.Listeners(m.listeners(a)...)
	}

	return nil
}

// Config returns the settings the package started with.
func (a *Auditor) Config() Config {
	return a.cfg
}

// Disable stops auditing in the whole application until [Auditor.Enable],
// for example around a data migration. To stop it for one piece of work
// only, pass the context from [Without] instead.
func (a *Auditor) Disable() {
	a.disabled.Store(true)
}

// Enable turns auditing back on after [Auditor.Disable].
func (a *Auditor) Enable() {
	a.disabled.Store(false)
}

// Disabled reports whether [Auditor.Disable] turned auditing off.
func (a *Auditor) Disabled() bool {
	return a.disabled.Load()
}

// From returns the Auditor that ctx's application installed. It panics if
// the application didn't list the package.
func From(ctx context.Context) *Auditor {
	return laravel.ServicesOf[*Auditor](ctx)
}

var _ laravel.Package = (*Auditor)(nil)
