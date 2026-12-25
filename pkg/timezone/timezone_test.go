package timezone_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/timezone"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestLoadValidationAndCaching(t *testing.T) {
	origLocal := time.Local

	utc, err := timezone.Load("UTC")
	if err != nil || utc != time.UTC {
		t.Fatalf("Load(UTC) = %v, %v", utc, err)
	}

	ny1, err := timezone.Load("America/New_York")
	if err != nil || ny1 == nil {
		t.Fatalf("Load(America/New_York) failed: %v", err)
	}
	ny2, err := timezone.Load("America/New_York")
	if err != nil || ny1 != ny2 {
		t.Fatalf("Load did not return cached location pointer: %p vs %p (%v)", ny1, ny2, err)
	}

	if _, err := timezone.Load("Etc/GMT+5"); err != nil {
		t.Fatalf("Load(Etc/GMT+5) failed: %v", err)
	}

	rejected := []string{
		"",
		"Local",
		"local",
		"LOCAL",
		"../UTC",
		"America/../UTC",
		"./UTC",
		"/America/New_York",
		"America/New_York/",
		"America//New_York",
		"America\\New_York",
		"America/New_York\x00",
		"America/New_York\n",
		"America/New York",
		strings.Repeat("A", 129),
		"Mars/Olympus_Mons",
	}
	for _, bad := range rejected {
		if loc, err := timezone.Load(bad); !errors.Is(err, timezone.ErrInvalidZone) || loc != nil {
			t.Fatalf("Load(%q) = %v, %v; want ErrInvalidZone", bad, loc, err)
		}
	}

	if time.Local != origLocal {
		t.Fatal("time.Local was mutated")
	}
}

func TestUTCAndIn(t *testing.T) {
	ny, err := timezone.Load("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	var zero time.Time
	if got := timezone.UTC(zero); !got.IsZero() {
		t.Fatalf("UTC(zero) was non-zero: %v", got)
	}
	if got := timezone.In(zero, ny); !got.IsZero() {
		t.Fatalf("In(zero, ny) was non-zero: %v", got)
	}

	instant := time.Date(2026, 7, 4, 12, 30, 0, 0, ny) // EDT (-04:00)
	asUTC := timezone.UTC(instant)
	if asUTC.Location() != time.UTC || asUTC.Hour() != 16 || asUTC.Minute() != 30 {
		t.Fatalf("UTC conversion wrong: %v", asUTC)
	}

	back := timezone.In(asUTC, ny)
	if back.Location() != ny || back.Hour() != 12 || back.Minute() != 30 {
		t.Fatalf("In conversion wrong: %v", back)
	}

	nilLoc := timezone.In(instant, nil)
	if nilLoc.Location() != time.UTC || !nilLoc.Equal(instant) {
		t.Fatalf("In(nil) did not default to UTC: %v", nilLoc)
	}
}

func TestStartOfDayAndDayRangeDST(t *testing.T) {
	ny, err := timezone.Load("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	// Normal winter day: 24 hours.
	s, e := timezone.DayRange(2026, time.January, 15, ny)
	if s.Location() != time.UTC || e.Location() != time.UTC {
		t.Fatalf("DayRange not UTC: %v %v", s, e)
	}
	if e.Sub(s) != 24*time.Hour {
		t.Fatalf("normal day duration = %v, want 24h", e.Sub(s))
	}

	// Spring-forward in America/New_York: 2026-03-08 (clocks skip 02:00->03:00, 23h day).
	springStart, springEnd := timezone.DayRange(2026, time.March, 8, ny)
	wantSpringStart := time.Date(2026, time.March, 8, 5, 0, 0, 0, time.UTC) // 00:00 EST
	wantSpringEnd := time.Date(2026, time.March, 9, 4, 0, 0, 0, time.UTC)   // 00:00 EDT
	if !springStart.Equal(wantSpringStart) || !springEnd.Equal(wantSpringEnd) || springEnd.Sub(springStart) != 23*time.Hour {
		t.Fatalf("spring-forward range = [%v, %v) dur=%v; want [%v, %v) dur=23h", springStart, springEnd, springEnd.Sub(springStart), wantSpringStart, wantSpringEnd)
	}

	// Fall-back in America/New_York: 2026-11-01 (01:00-02:00 repeats, 25h day).
	fallStart, fallEnd := timezone.DayRange(2026, time.November, 1, ny)
	wantFallStart := time.Date(2026, time.November, 1, 4, 0, 0, 0, time.UTC) // 00:00 EDT
	wantFallEnd := time.Date(2026, time.November, 2, 5, 0, 0, 0, time.UTC)   // 00:00 EST
	if !fallStart.Equal(wantFallStart) || !fallEnd.Equal(wantFallEnd) || fallEnd.Sub(fallStart) != 25*time.Hour {
		t.Fatalf("fall-back range = [%v, %v) dur=%v; want [%v, %v) dur=25h", fallStart, fallEnd, fallEnd.Sub(fallStart), wantFallStart, wantFallEnd)
	}

	// StartOfDay on a late-evening UTC instant that is still the previous calendar day in NY.
	lateUTC := time.Date(2026, time.November, 2, 3, 30, 0, 0, time.UTC) // 2026-11-01 22:30 EST
	sod := timezone.StartOfDay(lateUTC, ny)
	if sod.Location() != ny || !sod.Equal(wantFallStart) {
		t.Fatalf("StartOfDay(%v, NY) = %v, want %v", lateUTC, sod, wantFallStart)
	}
	if !timezone.StartOfDay(time.Time{}, ny).IsZero() {
		t.Fatal("StartOfDay did not preserve zero time")
	}

	// Nil loc defaults to UTC and year rollover works.
	decStart, decEnd := timezone.DayRange(2026, time.December, 31, nil)
	if !decStart.Equal(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)) || !decEnd.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("year rollover wrong: [%v, %v)", decStart, decEnd)
	}
}

func TestParseLocal(t *testing.T) {
	ny, err := timezone.Load("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	// Summer EDT (-04:00).
	got, err := timezone.ParseLocal("2006-01-02 15:04", "2026-07-04 09:15", ny)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 7, 4, 13, 15, 0, 0, time.UTC)
	if got.Location() != time.UTC || !got.Equal(want) {
		t.Fatalf("ParseLocal summer = %v, want %v", got, want)
	}

	// Winter EST (-05:00).
	got, err = timezone.ParseLocal("2006-01-02 15:04", "2026-01-15 09:15", ny)
	if err != nil {
		t.Fatal(err)
	}
	want = time.Date(2026, 1, 15, 14, 15, 0, 0, time.UTC)
	if got.Location() != time.UTC || !got.Equal(want) {
		t.Fatalf("ParseLocal winter = %v, want %v", got, want)
	}

	// Nil loc defaults to UTC.
	got, err = timezone.ParseLocal("2006-01-02 15:04", "2026-01-15 09:15", nil)
	if err != nil || !got.Equal(time.Date(2026, 1, 15, 9, 15, 0, 0, time.UTC)) {
		t.Fatalf("ParseLocal nil loc = %v, %v", got, err)
	}

	// Invalid input fails.
	if _, err := timezone.ParseLocal("2006-01-02", "not-a-date", ny); err == nil {
		t.Fatal("invalid input accepted")
	}
}

func TestContextMiddlewareAndConcurrency(t *testing.T) {
	if timezone.FromContext(context.Background()) != time.UTC {
		t.Fatal("unset context did not default to UTC")
	}
	if timezone.FromContext(nil) != time.UTC {
		t.Fatal("nil context did not default to UTC")
	}

	tokyo, err := timezone.Load("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	london, err := timezone.Load("Europe/London")
	if err != nil {
		t.Fatal(err)
	}

	ctx := timezone.WithLocation(context.Background(), tokyo)
	if timezone.FromContext(ctx) != tokyo {
		t.Fatal("WithLocation did not attach location")
	}
	if timezone.Now(ctx).Location() != tokyo {
		t.Fatal("Now did not use context location")
	}
	// Passing nil explicitly resets to UTC instead of inheriting outer location.
	if timezone.FromContext(timezone.WithLocation(ctx, nil)) != time.UTC {
		t.Fatal("WithLocation(ctx, nil) did not reset to UTC")
	}

	mw := timezone.Middleware(func(r *http.Request) (*time.Location, error) {
		switch r.Header.Get("X-TZ") {
		case "tokyo":
			return tokyo, nil
		case "london":
			return london, nil
		case "err":
			return nil, errors.New("lookup failed")
		default:
			return nil, nil
		}
	})
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(timezone.FromContext(r.Context()).String()))
	}))

	cases := []struct {
		header string
		want   string
	}{
		{"tokyo", "Asia/Tokyo"},
		{"london", "Europe/London"},
		{"err", "UTC"},
		{"", "UTC"},
	}
	var wg sync.WaitGroup
	for range 12 {
		for _, tc := range cases {
			wg.Go(func() {
				req := httptest.NewRequest("GET", "/", nil)
				if tc.header != "" {
					req.Header.Set("X-TZ", tc.header)
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Body.String() != tc.want {
					t.Errorf("header=%q got=%q want=%q", tc.header, rec.Body.String(), tc.want)
				}
				// Concurrent Load cache safety.
				if _, err := timezone.Load("America/New_York"); err != nil {
					t.Errorf("concurrent Load failed: %v", err)
				}
			})
		}
	}
	wg.Wait()

	// Nil resolver falls back to UTC cleanly.
	nilMW := timezone.Middleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if timezone.FromContext(r.Context()) != time.UTC {
			t.Error("nil resolver did not fall back to UTC")
		}
	}))
	nilMW.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

type tzEvent struct {
	ID         int64
	Label      string
	HappenedAt time.Time
}

func (tzEvent) TableName() string { return "timezone_test_events" }

func TestPostgresTimestamptzDayRangeRoundTrip(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })

	if err := db.Exec(`DROP TABLE IF EXISTS timezone_test_events;
		CREATE TABLE timezone_test_events (
			id BIGSERIAL PRIMARY KEY,
			label TEXT NOT NULL,
			happened_at TIMESTAMPTZ NOT NULL
		);`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP TABLE IF EXISTS timezone_test_events") })

	ny, err := timezone.Load("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	springStart, springEnd := timezone.DayRange(2026, time.March, 8, ny)
	fallStart, fallEnd := timezone.DayRange(2026, time.November, 1, ny)

	events := []tzEvent{
		// Around 23h spring-forward day (2026-03-08 in NY).
		{Label: "before-spring", HappenedAt: springStart.Add(-time.Microsecond)},
		{Label: "spring-start", HappenedAt: springStart},
		{Label: "spring-mid", HappenedAt: springStart.Add(3 * time.Hour)},
		{Label: "spring-last", HappenedAt: springEnd.Add(-time.Microsecond)},
		{Label: "after-spring", HappenedAt: springEnd},
		// Around 25h fall-back day (2026-11-01 in NY).
		{Label: "before-fall", HappenedAt: fallStart.Add(-time.Microsecond)},
		{Label: "fall-start", HappenedAt: fallStart},
		{Label: "fall-extra-hour", HappenedAt: fallStart.Add(24 * time.Hour)}, // 23:00 EST, still Nov 1!
		{Label: "fall-last", HappenedAt: fallEnd.Add(-time.Microsecond)},
		{Label: "after-fall", HappenedAt: fallEnd},
	}
	if err := db.Create(&events).Error; err != nil {
		t.Fatal(err)
	}

	var springRows []tzEvent
	if err := db.Where("happened_at >= ? AND happened_at < ?", springStart, springEnd).Order("happened_at ASC").Find(&springRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(springRows) != 3 || springRows[0].Label != "spring-start" || springRows[1].Label != "spring-mid" || springRows[2].Label != "spring-last" {
		t.Fatalf("spring-forward query mismatch: %+v", springRows)
	}
	if !timezone.UTC(springRows[0].HappenedAt).Equal(springStart) {
		t.Fatalf("round-trip mismatch: got %v want %v", springRows[0].HappenedAt, springStart)
	}

	var fallRows []tzEvent
	if err := db.Where("happened_at >= ? AND happened_at < ?", fallStart, fallEnd).Order("happened_at ASC").Find(&fallRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(fallRows) != 3 || fallRows[0].Label != "fall-start" || fallRows[1].Label != "fall-extra-hour" || fallRows[2].Label != "fall-last" {
		t.Fatalf("fall-back query mismatch: %+v", fallRows)
	}
	// Verify the 24th hour of the 25-hour day displays as 2026-11-01 23:00 EST in NY.
	localExtra := timezone.In(fallRows[1].HappenedAt, ny)
	if localExtra.Day() != 1 || localExtra.Hour() != 23 {
		t.Fatalf("expected Nov 1 23:00 local, got %v", localExtra)
	}
}
