package fixtures_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/fixtures"
)

type apiAccount struct {
	ID           int64  `gorm:"primaryKey"`
	Username     string `gorm:"uniqueIndex;not null"`
	DisplayName  string `gorm:"not null"`
	PasswordHash string `gorm:"not null" json:"-"`
	RecoveryKey  string `gorm:"not null" fixtures:"-"`
	InternalNote string `gorm:"not null"`
}

func (apiAccount) TableName() string           { return "fixture_accounts" }
func (apiAccount) NaturalKeyColumns() []string { return []string{"username"} }

func TestNaturalKeysAndSecretExclusion(t *testing.T) {
	fixture := postgres.New(t)
	ctx := t.Context()

	if err := fixture.DB.WithContext(ctx).Exec(`
		CREATE TABLE fixture_accounts (
			id BIGSERIAL PRIMARY KEY,
			username TEXT NOT NULL UNIQUE,
			display_name TEXT NOT NULL,
			password_hash TEXT NOT NULL DEFAULT '',
			recovery_key TEXT NOT NULL DEFAULT '',
			internal_note TEXT NOT NULL DEFAULT ''
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	if err := fixture.DB.WithContext(ctx).Create(&apiAccount{
		Username:     "ada",
		DisplayName:  "Ada Lovelace",
		PasswordHash: "$2a$12$secret_bcrypt_hash",
		RecoveryKey:  "secret-recovery-token",
		InternalNote: "ops-only-note",
	}).Error; err != nil {
		t.Fatal(err)
	}

	models, err := cicadel.ModelRegistry([]cicadel.App{{
		Name:   "auth",
		Models: []cicadel.Model{cicadel.ModelOf[apiAccount]("account", "fixture_accounts")},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Default dump excludes json:"-" and fixtures:"-" fields automatically.
	var buf bytes.Buffer
	if err := fixtures.DumpWithOptions(ctx, fixture.DB, models, &buf, fixtures.DumpOptions{
		NaturalKeys:   true,
		ExcludeFields: map[string][]string{"auth.account": {"internal_note"}},
	}); err != nil {
		t.Fatalf("DumpWithOptions: %v", err)
	}
	dumped := buf.String()
	for _, leaked := range []string{"secret_bcrypt_hash", "secret-recovery-token", "password_hash", "recovery_key", "ops-only-note", `"pk"`} {
		if strings.Contains(dumped, leaked) {
			t.Fatalf("dump leaked or included %q:\n%s", leaked, dumped)
		}
	}
	if !strings.Contains(dumped, `"natural_key":["ada"]`) || !strings.Contains(dumped, `"display_name":"Ada Lovelace"`) {
		t.Fatalf("unexpected natural-key dump:\n%s", dumped)
	}

	// Load updates existing row by natural key without clobbering excluded secret columns,
	// and inserts new rows cleanly.
	updateFixture := fixtures.Fixture{
		Name: "accounts.json",
		Data: []byte(`[
			{"model":"auth.account","natural_key":["ada"],"fields":{"display_name":"Ada King"}},
			{"model":"auth.account","natural_key":["grace"],"fields":{"display_name":"Grace Hopper"}}
		]`),
	}
	n, err := fixtures.Load(ctx, fixture.DB, models, updateFixture)
	if err != nil || n != 2 {
		t.Fatalf("Load natural keys: n=%d err=%v", n, err)
	}

	var ada, grace apiAccount
	if err := fixture.DB.WithContext(ctx).Where("username = ?", "ada").First(&ada).Error; err != nil {
		t.Fatal(err)
	}
	if ada.DisplayName != "Ada King" || ada.PasswordHash != "$2a$12$secret_bcrypt_hash" || ada.RecoveryKey != "secret-recovery-token" {
		t.Fatalf("natural-key update corrupted row: %+v", ada)
	}
	if err := fixture.DB.WithContext(ctx).Where("username = ?", "grace").First(&grace).Error; err != nil {
		t.Fatal(err)
	}
	if grace.DisplayName != "Grace Hopper" || grace.ID <= ada.ID {
		t.Fatalf("unexpected inserted natural-key row: %+v", grace)
	}

	// Reject malformed natural-key fixtures without writing anything.
	for _, bad := range []string{
		`[{"model":"auth.account","pk":1,"natural_key":["x"],"fields":{}}]`,
		`[{"model":"auth.account","fields":{"display_name":"none"}}]`,
		`[{"model":"auth.account","natural_key":["a","b"],"fields":{}}]`,
		`[{"model":"auth.account","natural_key":[null],"fields":{}}]`,
		`[{"model":"auth.account","natural_key":["x"],"fields":{"username":"y"}}]`,
	} {
		if _, err := fixtures.Load(ctx, fixture.DB, models, fixtures.Fixture{Name: "bad.json", Data: []byte(bad)}); err == nil {
			t.Errorf("accepted invalid natural-key fixture: %s", bad)
		}
	}
}
