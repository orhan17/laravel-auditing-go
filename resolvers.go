package auditing

import (
	"context"
	"strconv"

	"go.laravel.com/auth"
	"go.laravel.com/model"
	"go.laravel.com/web"
)

// Resolver returns a value stored with each audit, such as the request's
// URL, from the context of the write. A nil result stores NULL.
type Resolver func(ctx context.Context) *string

// User is the user that made a change, as an audit stores it.
type User struct {
	// Type is the user model's morph name, such as user.
	Type string
	// ID is the user's integer key.
	ID int64
}

// UserResolver returns the user that made a change, or nil when nobody did,
// such as a guest or a scheduled task.
type UserResolver func(ctx context.Context) *User

// AuthUser resolves the user that is logged in on ctx with Laravel Go's
// authentication, and stores the morph name of the user model U with it.
// Use it when your user model isn't named User:
//
//	auditing.New(func(cfg *auditing.Config) {
//		cfg.User = auditing.AuthUser[models.Admin]()
//	})
func AuthUser[U any]() UserResolver {
	return authUser(model.MorphName[U]())
}

// authUser resolves the logged-in user with the morph name morph. A user
// whose ID isn't an integer doesn't fit the user_id column, so it resolves to
// nobody.
func authUser(morph string) UserResolver {
	return func(ctx context.Context) *User {
		id, err := strconv.ParseInt(auth.ID(ctx), 10, 64)
		if err != nil {
			return nil
		}

		return &User{Type: morph, ID: id}
	}
}

// ResolveURL returns the request's full URL, or "console" outside a request,
// as the PHP package's UrlResolver does for a command.
func ResolveURL(ctx context.Context) *string {
	request, ok := requestOf(ctx)
	if !ok {
		return new("console")
	}

	return new(request.url)
}

// ResolveIPAddress returns the client's IP address, which respects the
// proxies that the application trusts, or nil outside a request.
func ResolveIPAddress(ctx context.Context) *string {
	request, ok := requestOf(ctx)
	if !ok {
		return nil
	}

	return new(request.ip)
}

// ResolveUserAgent returns the request's User-Agent header, or nil outside a
// request.
func ResolveUserAgent(ctx context.Context) *string {
	request, ok := requestOf(ctx)
	if !ok {
		return nil
	}

	return new(request.userAgent)
}

// request is what the resolvers read from a request.
type request struct {
	url, ip, userAgent string
}

type requestKey struct{}

// requestOf returns the request that ctx belongs to, and reports whether it
// belongs to one. Contexts derived from a request, such as a transaction's,
// carry what [CaptureRequest] stored.
func requestOf(ctx context.Context) (request, bool) {
	if captured, ok := ctx.Value(requestKey{}).(request); ok {
		return captured, true
	}
	if r, ok := ctx.(*web.Request); ok {
		return capture(r), true
	}

	return request{}, false
}

func capture(r *web.Request) request {
	return request{url: r.FullURL(), ip: r.IP(), userAgent: r.Header.Get("User-Agent")}
}

// CaptureRequest is global middleware that keeps the request's URL, IP
// address and user agent in its context, so audits written in a transaction
// or in code that only gets a context.Context still record them. The package
// adds it to every application that installs it.
type CaptureRequest struct{}

// Handle stores the request's data in its context and calls next.
func (CaptureRequest) Handle(r *web.Request, next web.Next) *web.Response {
	return next(r.WithContext(context.WithValue(r.Context(), requestKey{}, capture(r))))
}
