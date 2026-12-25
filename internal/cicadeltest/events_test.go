package cicadeltest

import (
	"context"
	"errors"
	"github.com/cicadalabsmv/cicadel"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type order struct{ ID int }

// shopApp declares an event and emits it from a route, a command and its
// Start hook, the three paths the application must carry the dispatcher on.
func shopApp(placed *events.Event[order]) cicadel.App {
	return cicadel.App{
		Name:     "shop",
		Manifest: &cicadel.Manifest{Module: "example.com/shop", Version: "v1.0.0", API: cicadel.AppAPIVersion},
		Events:   []events.Declaration{placed},
		Routes: []urls.Route{urls.Path("POST", "/orders", "shop:orders", func(w http.ResponseWriter, r *http.Request) {
			if err := placed.Emit(r.Context(), order{1}); err != nil {
				http.Error(w, "rejected", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)
		})},
		Commands: map[string]cicadel.Command{"replay": func(ctx context.Context, _ []string) error { return placed.Emit(ctx, order{2}) }},
		Start: func(ctx context.Context) (cicadel.Cleanup, error) {
			if err := placed.Emit(ctx, order{3}); err != nil {
				return nil, err
			}
			return func(ctx context.Context) error { return placed.Emit(ctx, order{4}) }, nil
		},
	}
}

type ledger struct {
	mu  sync.Mutex
	ids []int
}

func (l *ledger) record() events.Handler[order] {
	return func(_ context.Context, o order) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.ids = append(l.ids, o.ID)
		return nil
	}
}
func (l *ledger) got() []int { l.mu.Lock(); defer l.mu.Unlock(); return append([]int(nil), l.ids...) }

func eventSettings() settings.Settings {
	s := settings.Defaults()
	s.Debug = true
	s.SecretKey = strings.Repeat("k", 50)
	return s
}

func TestEventsReachSubscribersOnEveryApplicationPath(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	var seen ledger
	// The subscriber is listed before the shop; dependency order still runs
	// the shop first, and the subscriber depends on it.
	billing := cicadel.App{Name: "billing", DependsOn: []string{"shop"}, Subscriptions: []events.Subscription{placed.Handle(seen.record())}}
	app, err := cicadel.New(eventSettings(), []cicadel.App{billing, shopApp(placed)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("POST", "/orders", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d", rec.Code)
	}
	command, ok := app.Command("shop:replay")
	if !ok {
		t.Fatal("command missing")
	}
	if err := command(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := seen.got(); len(got) != 4 || got[0] != 3 || got[1] != 1 || got[2] != 2 || got[3] != 4 {
		t.Fatalf("delivered %v, want start, request, command, cleanup", got)
	}
	if subs := app.Events().Subscribers(placed); len(subs) != 1 || subs[0] != "billing" {
		t.Fatalf("subscribers %v", subs)
	}
}

func TestApplicationContextCarriesServices(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	var seen ledger
	app, err := cicadel.New(eventSettings(), []cicadel.App{shopApp(placed), {Name: "jobs", Subscriptions: []events.Subscription{placed.Handle(seen.record())}}})
	if err != nil {
		t.Fatal(err)
	}
	// Background work outside a request: without Context nothing is delivered.
	if err := placed.Emit(context.Background(), order{9}); err != nil || len(seen.got()) != 0 {
		t.Fatalf("emitted without dispatcher: %v %v", err, seen.got())
	}
	ctx := app.Context(context.Background())
	if err := placed.Emit(ctx, order{10}); err != nil || len(seen.got()) != 1 {
		t.Fatalf("Context did not attach the dispatcher: %v %v", err, seen.got())
	}
	if _, err := signing.For(ctx, "jobs"); err != nil {
		t.Fatalf("Context did not attach signing keys: %v", err)
	}
}

func TestEventHandlerErrorReachesEmitter(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	refused := errors.New("credit limit")
	app, err := cicadel.New(eventSettings(), []cicadel.App{shopApp(placed), {Name: "credit", Subscriptions: []events.Subscription{placed.Handle(func(_ context.Context, o order) error {
		if o.ID == 1 {
			return refused
		}
		return nil
	})}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("POST", "/orders", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("handler error ignored: %d", rec.Code)
	}
}

func TestEventStartFailureCleansUp(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	app, err := cicadel.New(eventSettings(), []cicadel.App{shopApp(placed), {Name: "strict", Subscriptions: []events.Subscription{placed.Handle(func(context.Context, order) error { return errors.New("not yet") })}}})
	if err != nil {
		t.Fatal(err)
	}
	err = app.Start(context.Background())
	var handlerErr *events.HandlerError
	if !errors.As(err, &handlerErr) || handlerErr.App != "strict" || !strings.Contains(err.Error(), "start app shop") {
		t.Fatalf("start error: %v", err)
	}
}

func TestEventContributionsAreValidated(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	foreign := events.New[order]("shop", "refunded")
	cases := map[string][]cicadel.App{
		"belongs to app shop":       {{Name: "billing", Events: []events.Declaration{placed}}},
		"no installed app declares": {{Name: "billing", Subscriptions: []events.Subscription{foreign.Handle(func(context.Context, order) error { return nil })}}},
		"nil handler":               {{Name: "billing", Subscriptions: []events.Subscription{placed.Handle(nil)}}, shopApp(placed)},
	}
	for want, apps := range cases {
		if _, err := cicadel.New(eventSettings(), apps); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// Removing the declaring app reports which app the subscriber needs.
	_, err := cicadel.New(eventSettings(), []cicadel.App{{Name: "billing", Subscriptions: []events.Subscription{placed.Handle(func(context.Context, order) error { return nil })}}})
	if err == nil || !strings.Contains(err.Error(), "is app shop installed?") {
		t.Fatalf("missing owner: %v", err)
	}
}

func TestInstalledAppsCopiesEventContributions(t *testing.T) {
	placed := events.New[order]("shop", "order_placed")
	app, err := cicadel.New(eventSettings(), []cicadel.App{shopApp(placed)})
	if err != nil {
		t.Fatal(err)
	}
	copied := app.InstalledApps()
	copied[0].Events[0] = nil
	if app.InstalledApps()[0].Events[0] == nil {
		t.Fatal("descriptor events are shared with callers")
	}
}
