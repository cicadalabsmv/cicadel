package migrations

import (
	"strings"
	"testing"

	"gorm.io/gorm/schema"
)

// OrganisationMembershipInvitationAcceptanceAuditTrailEntry has a 65-byte
// implicit table name. GORM never shortens table, column or join-table names
// at runtime, so a migration that shortened them would create objects the
// application cannot find. Generation must reject them and ask for an explicit
// name instead.
type OrganisationMembershipInvitationAcceptanceAuditTrailEntry struct {
	ID int64 `gorm:"primaryKey"`
}

type implicitLongColumn struct {
	ID                                                               int64 `gorm:"primaryKey"`
	TheNumberOfTimesThisRecordWasReviewedByAnExternalAuditorThisYear int64
}

func (implicitLongColumn) TableName() string { return "implicit_long_column" }

type implicitJoinTag struct {
	ID int64 `gorm:"primaryKey"`
}

func (implicitJoinTag) TableName() string { return "implicit_join_tags" }

type implicitLongJoinOwnerWithAVeryLongModelNameForTheJoinColumn struct {
	ID   int64             `gorm:"primaryKey"`
	Tags []implicitJoinTag `gorm:"many2many:implicit_join_links"`
}

func (implicitLongJoinOwnerWithAVeryLongModelNameForTheJoinColumn) TableName() string {
	return "implicit_join_owners"
}

func TestOverlongImplicitRuntimeNamesRejected(t *testing.T) {
	for name, c := range map[string]struct {
		models []any
		want   []string
	}{
		"table":       {[]any{OrganisationMembershipInvitationAcceptanceAuditTrailEntry{}}, []string{"organisation_membership_invitation_acceptance_audit_trail_entries", "65 bytes", "TableName"}},
		"column":      {[]any{implicitLongColumn{}}, []string{"the_number_of_times_this_record_was_reviewed_by_an_external_auditor_this_year", "column:"}},
		"join column": {[]any{implicitLongJoinOwnerWithAVeryLongModelNameForTheJoinColumn{}, implicitJoinTag{}}, []string{"implicit_join_links", "joinForeignKey"}},
	} {
		_, err := Snapshot(c.models, nil)
		if err == nil {
			t.Fatalf("%s: overlong implicit runtime name was shortened instead of rejected", name)
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: error %q lacks %q", name, err, want)
			}
		}
	}
	// The name GORM uses at runtime is the full name: shortening it in the
	// schema could never match.
	if got := (schema.NamingStrategy{}).TableName("OrganisationMembershipInvitationAcceptanceAuditTrailEntry"); len(got) <= 63 {
		t.Fatalf("GORM runtime table name unexpectedly short: %q", got)
	}
}
