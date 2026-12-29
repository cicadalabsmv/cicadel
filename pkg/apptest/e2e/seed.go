package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Persona describes a synthetic test user belonging to a role and tenant.
type Persona struct {
	Role        string
	Email       string
	Password    string
	DisplayName string
	TenantSlug  string
}

// TenantFixture defines a synthetic multi-tenant showcase organization with
// realistic non-PII personas for E2E verification and tenant isolation tests.
type TenantFixture struct {
	Slug     string
	Name     string
	Domain   string
	Timezone string
	Personas map[string]Persona
}

// DefaultTenants returns Tenant A (primary showcase org: Northstar Studio) and
// Tenant B (isolation mirror org: Harbor Works) with realistic RFC 2606
// .example.test synthetic personas and zero real PII.
func DefaultTenants() (primary, mirror TenantFixture) {
	primary = TenantFixture{
		Slug:     "northstar-studio",
		Name:     "Northstar Studio",
		Domain:   "northstar.example.test",
		Timezone: "America/New_York",
		Personas: map[string]Persona{
			"admin": {
				Role:        "admin",
				Email:       "maya.chen@northstar.example.test",
				Password:    "Northstar-Admin-2026!",
				DisplayName: "Maya Chen",
				TenantSlug:  "northstar-studio",
			},
			"manager": {
				Role:        "manager",
				Email:       "devon.patel@northstar.example.test",
				Password:    "Northstar-Manager-2026!",
				DisplayName: "Devon Patel",
				TenantSlug:  "northstar-studio",
			},
			"member": {
				Role:        "member",
				Email:       "claire.okonkwo@northstar.example.test",
				Password:    "Northstar-Member-2026!",
				DisplayName: "Claire Okonkwo",
				TenantSlug:  "northstar-studio",
			},
			"customer": {
				Role:        "customer",
				Email:       "samir.haddad@northstar.example.test",
				Password:    "Northstar-Customer-2026!",
				DisplayName: "Samir Haddad",
				TenantSlug:  "northstar-studio",
			},
		},
	}

	mirror = TenantFixture{
		Slug:     "harbor-works",
		Name:     "Harbor Works",
		Domain:   "harbor.example.test",
		Timezone: "America/Chicago",
		Personas: map[string]Persona{
			"admin": {
				Role:        "admin",
				Email:       "elena.brooks@harbor.example.test",
				Password:    "Harbor-Admin-2026!",
				DisplayName: "Elena Brooks",
				TenantSlug:  "harbor-works",
			},
			"manager": {
				Role:        "manager",
				Email:       "marcus.okafor@harbor.example.test",
				Password:    "Harbor-Manager-2026!",
				DisplayName: "Marcus Okafor",
				TenantSlug:  "harbor-works",
			},
			"member": {
				Role:        "member",
				Email:       "priya.nair@harbor.example.test",
				Password:    "Harbor-Member-2026!",
				DisplayName: "Priya Nair",
				TenantSlug:  "harbor-works",
			},
			"customer": {
				Role:        "customer",
				Email:       "liam.kovacs@harbor.example.test",
				Password:    "Harbor-Customer-2026!",
				DisplayName: "Liam Kovacs",
				TenantSlug:  "harbor-works",
			},
		},
	}
	return primary, mirror
}

// BusinessClock computes deterministic relative timestamps anchored in a
// business timezone (defaulting to UTC if Location is nil).
type BusinessClock struct {
	Location *time.Location
	NowFunc  func() time.Time
}

// NewBusinessClock loads an IANA timezone name (falling back to time.UTC if
// unavailable) and returns a BusinessClock anchored to it.
func NewBusinessClock(tz string) BusinessClock {
	loc, err := time.LoadLocation(strings.TrimSpace(tz))
	if err != nil || loc == nil {
		loc = time.UTC
	}
	return BusinessClock{Location: loc}
}

// Now returns the current time in the clock's Location.
func (c BusinessClock) Now() time.Time {
	loc := c.Location
	if loc == nil {
		loc = time.UTC
	}
	nowFn := c.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	return nowFn().In(loc)
}

// DaysAgo returns a timestamp exactly n calendar days before Now in Location.
func (c BusinessClock) DaysAgo(n int) time.Time {
	return c.Now().AddDate(0, 0, -n)
}

// DaysFromNow returns a timestamp exactly n calendar days after Now in Location.
func (c BusinessClock) DaysFromNow(n int) time.Time {
	return c.Now().AddDate(0, 0, n)
}

// HoursFromNow returns a timestamp n hours after Now in Location.
func (c BusinessClock) HoursFromNow(n int) time.Time {
	return c.Now().Add(time.Duration(n) * time.Hour)
}

var uniqueSeq atomic.Uint64

// UniqueSuffix returns a collision-free suffix combining an atomic counter,
// a sanitized snippet of t.Name(), and a short random hex token. Safe across t.Parallel().
func UniqueSuffix(t testing.TB) string {
	seq := uniqueSeq.Add(1)
	var b [4]byte
	_, _ = rand.Read(b[:])
	tag := "e2e"
	if t != nil && t.Name() != "" {
		tag = sanitizeIdent(t.Name(), 18)
	}
	return fmt.Sprintf("%s-%d-%s", tag, seq, hex.EncodeToString(b[:]))
}

// UniqueRecord returns a parallel-safe synthetic record identifier with prefix.
func UniqueRecord(t testing.TB, prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = "item"
	}
	return fmt.Sprintf("%s-%s", p, UniqueSuffix(t))
}

func sanitizeIdent(s string, maxLen int) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '/':
			b.WriteByte('-')
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "e2e"
	}
	return out
}
