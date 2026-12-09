package service

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Who is making a write. s.tx copies these onto every transaction (set_config, local) so the activity_log
// triggers can record them. Empty values are recorded as "no actor" / app 'db'.
type actor struct{ id, role, app string }

type actorKey struct{}

var apps = []string{"customer", "merchant", "rider", "admin"}

func actorOf(ctx context.Context) actor {
	a, _ := ctx.Value(actorKey{}).(actor)
	return a
}

func withActor(ctx context.Context, f func(*actor)) context.Context {
	a := actorOf(ctx)
	f(&a)
	return context.WithValue(ctx, actorKey{}, a)
}

// WithApp records the calling app from the X-Tazafy-App header value. Anything outside the allow-list is 'unknown'.
func WithApp(ctx context.Context, header string) context.Context {
	if !slices.Contains(apps, header) {
		header = "unknown"
	}
	return SetApp(ctx, header)
}

// SetApp sets the app verbatim, for non-HTTP callers ('system', 'cli').
func SetApp(ctx context.Context, app string) context.Context {
	return withActor(ctx, func(a *actor) { a.app = app })
}

// WithRole sets the actor role: system, customer, shop_owner, shop_staff, rider (admin, platform_owner arrive with the admin API).
func WithRole(ctx context.Context, role string) context.Context {
	return withActor(ctx, func(a *actor) { a.role = role })
}

// WithActorID sets the signed-in user.
func WithActorID(ctx context.Context, id string) context.Context {
	return withActor(ctx, func(a *actor) { a.id = id })
}

// WithSystem marks ctx as a background job: app 'system', role 'system'.
func WithSystem(ctx context.Context) context.Context {
	return WithRole(SetApp(ctx, "system"), "system")
}

// SetActorTx applies the actor to tx. Transaction-local, so it never leaks to the next pooled use of the connection.
func SetActorTx(ctx context.Context, tx pgx.Tx, id, role, app string) error {
	_, err := tx.Exec(ctx, `select set_config('app.actor_id', $1, true), set_config('app.actor_role', $2, true), set_config('app.app', $3, true)`, id, role, app)
	return err
}

// setActorID switches the transaction's actor once a user becomes known (auth routes start as 'system').
func setActorID(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `select set_config('app.actor_id', $1, true)`, id)
	return err
}
