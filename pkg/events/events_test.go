package events_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/events"
)

type greeting struct{ Name string }

func TestEmitRunsHandlersInAppOrder(t *testing.T) {
	greeted := events.New[greeting]("greet", "greeted")
	var got []string
	record := func(label string) events.Handler[greeting] {
		return func(_ context.Context, g greeting) error {
			got = append(got, label+":"+g.Name)
			return nil
		}
	}
	d, err := events.NewDispatcher(
		events.App{Name: "greet", Events: []events.Declaration{greeted}, Subscriptions: []events.Subscription{greeted.Handle(record("self"))}},
		events.App{Name: "audit", Subscriptions: []events.Subscription{greeted.Handle(record("audit1")), greeted.Handle(record("audit2"))}},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := events.WithDispatcher(context.Background(), d)
	if err := greeted.Emit(ctx, greeting{"ada"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "self:ada,audit1:ada,audit2:ada" {
		t.Fatalf("order: %v", got)
	}
	if subs := d.Subscribers(greeted); strings.Join(subs, ",") != "greet,audit,audit" {
		t.Fatalf("subscribers: %v", subs)
	}
	if greeted.Name() != "greet.greeted" || greeted.Owner() != "greet" {
		t.Fatalf("identity: %s %s", greeted.Name(), greeted.Owner())
	}
}

func TestEmitWithoutDispatcherOrSubscribers(t *testing.T) {
	quiet := events.New[int]("greet", "quiet")
	if err := quiet.Emit(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	d, err := events.NewDispatcher(events.App{Name: "greet", Events: []events.Declaration{quiet}})
	if err != nil {
		t.Fatal(err)
	}
	if err := quiet.Emit(events.WithDispatcher(context.Background(), d), 1); err != nil {
		t.Fatal(err)
	}
	if events.FromContext(events.WithDispatcher(events.WithDispatcher(context.Background(), d), nil)) != nil {
		t.Fatal("nil dispatcher did not remove the inherited one")
	}
}

func TestHandlerErrorStopsEmission(t *testing.T) {
	ev := events.New[int]("greet", "counted")
	boom := errors.New("boom")
	ran := 0
	d, err := events.NewDispatcher(
		events.App{Name: "greet", Events: []events.Declaration{ev}},
		events.App{Name: "first", Subscriptions: []events.Subscription{ev.Handle(func(context.Context, int) error { ran++; return boom })}},
		events.App{Name: "second", Subscriptions: []events.Subscription{ev.Handle(func(context.Context, int) error { ran++; return nil })}},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = ev.Emit(events.WithDispatcher(context.Background(), d), 1)
	var handlerErr *events.HandlerError
	if !errors.As(err, &handlerErr) || handlerErr.App != "first" || handlerErr.Event != "greet.counted" || !errors.Is(err, boom) {
		t.Fatalf("error: %v", err)
	}
	if ran != 1 {
		t.Fatalf("handlers after the failing one ran: %d", ran)
	}
}

func TestCancellationStopsBeforeNextHandler(t *testing.T) {
	ev := events.New[int]("greet", "cancelled")
	ctx, cancel := context.WithCancel(context.Background())
	ran := 0
	d, err := events.NewDispatcher(events.App{Name: "greet", Events: []events.Declaration{ev}, Subscriptions: []events.Subscription{
		ev.Handle(func(context.Context, int) error { ran++; cancel(); return nil }),
		ev.Handle(func(context.Context, int) error { ran++; return nil }),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ev.Emit(events.WithDispatcher(ctx, d), 1); !errors.Is(err, context.Canceled) || ran != 1 {
		t.Fatalf("err=%v ran=%d", err, ran)
	}
}

func TestNestedEmissionIsBounded(t *testing.T) {
	ping := events.New[int]("greet", "ping")
	var d *events.Dispatcher
	maxSeen := 0
	d, err := events.NewDispatcher(events.App{Name: "greet", Events: []events.Declaration{ping}, Subscriptions: []events.Subscription{
		ping.Handle(func(ctx context.Context, n int) error {
			maxSeen = max(maxSeen, n)
			return ping.Emit(ctx, n+1)
		}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	err = ping.Emit(events.WithDispatcher(context.Background(), d), 1)
	if !errors.Is(err, events.ErrDepth) || maxSeen != events.MaxDepth {
		t.Fatalf("err=%v deepest=%d", err, maxSeen)
	}
}

func TestDispatcherValidation(t *testing.T) {
	owned := events.New[int]("greet", "owned")
	twin := events.New[int]("greet", "owned")
	foreign := events.New[int]("other", "thing")
	cases := map[string][]events.App{
		"belongs to app other":      {{Name: "greet", Events: []events.Declaration{foreign}}},
		"declared twice":            {{Name: "greet", Events: []events.Declaration{owned, owned}}},
		"another event value":       {{Name: "greet", Events: []events.Declaration{owned, twin}}},
		"nil event declaration":     {{Name: "greet", Events: []events.Declaration{nil}}},
		"no installed app declares": {{Name: "greet", Subscriptions: []events.Subscription{foreign.Handle(func(context.Context, int) error { return nil })}}},
		"nil handler":               {{Name: "greet", Events: []events.Declaration{owned}, Subscriptions: []events.Subscription{owned.Handle(nil)}}},
		"has no event":              {{Name: "greet", Subscriptions: []events.Subscription{{}}}},
		"missing or duplicate app":  {{Name: "greet"}, {Name: "greet"}},
	}
	for want, apps := range cases {
		if _, err := events.NewDispatcher(apps...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// A subscription refers to the declared value, not its name: a twin with
	// the same name that is not installed is rejected.
	_, err := events.NewDispatcher(events.App{Name: "greet", Events: []events.Declaration{owned}, Subscriptions: []events.Subscription{twin.Handle(func(context.Context, int) error { return nil })}})
	if err == nil {
		t.Fatal("subscription to an undeclared twin accepted")
	}
}

func TestNewRejectsInvalidLabels(t *testing.T) {
	for _, labels := range [][2]string{{"Greet", "x"}, {"greet", "Bad-Name"}, {"", "x"}, {"greet", ""}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted %q.%q", labels[0], labels[1])
				}
			}()
			events.New[int](labels[0], labels[1])
		}()
	}
}

func TestConcurrentEmit(t *testing.T) {
	ev := events.New[int]("greet", "concurrent")
	var mu sync.Mutex
	total := 0
	d, err := events.NewDispatcher(events.App{Name: "greet", Events: []events.Declaration{ev}, Subscriptions: []events.Subscription{
		ev.Handle(func(_ context.Context, n int) error { mu.Lock(); total += n; mu.Unlock(); return nil }),
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := events.WithDispatcher(context.Background(), d)
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if err := ev.Emit(ctx, 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if total != 64 {
		t.Fatalf("total %d", total)
	}
}
