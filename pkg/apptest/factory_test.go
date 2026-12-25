package apptest_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

type Member struct {
	ID    int64 `gorm:"primaryKey"`
	Email string
	Staff bool
}

func memberFactory() *apptest.Factory[Member] {
	return &apptest.Factory[Member]{Defaults: func(n int) Member {
		return Member{Email: fmt.Sprintf("member%d@example.com", n)}
	}}
}

func TestFactoryBuildSequencesAndOverrides(t *testing.T) {
	members := memberFactory()
	first := members.Build()
	staff := members.Build(func(m *Member) { m.Staff = true }, func(m *Member) { m.Email = "boss@example.com" })
	third := members.Build()
	if first.Email != "member1@example.com" || third.Email != "member3@example.com" {
		t.Fatal(first, third)
	}
	if !staff.Staff || staff.Email != "boss@example.com" {
		t.Fatal(staff)
	}
	var wg sync.WaitGroup
	seen := sync.Map{}
	for range 50 {
		wg.Go(func() {
			if _, dup := seen.LoadOrStore(members.Next(), true); dup {
				t.Error("duplicate sequence")
			}
		})
	}
	wg.Wait()
	var zero apptest.Factory[Member]
	if zero.Build() != (Member{}) {
		t.Fatal("factory without defaults must build the zero value")
	}
}

func TestFactoryCreatesRows(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec("CREATE TABLE members (id bigserial PRIMARY KEY, email text NOT NULL UNIQUE, staff boolean NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	members := memberFactory()
	created := members.CreateN(t, db, 3)
	boss := members.Create(t, postgres.Transaction(t, db), func(m *Member) { m.Staff = true })
	if created[0].ID == 0 || created[2].Email != "member3@example.com" || boss.Email != "member4@example.com" || !boss.Staff {
		t.Fatal(created, boss)
	}
	var count int64
	if err := db.Table("members").Count(&count).Error; err != nil || count != 3 {
		t.Fatalf("committed rows = %d, %v (transaction rows stay private)", count, err)
	}
}
