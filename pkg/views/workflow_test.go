package views

import (
	"context"
	"net/http"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"gorm.io/gorm"
)

type workflowTestItem struct {
	ID    int64  `gorm:"primaryKey"`
	Title string `gorm:"type:text;not null"`
}

func TestResourceWorkflowMetadataPropagation(t *testing.T) {
	resSpec := &workflows.Spec{
		ID:      "ADMIN-01",
		Roles:   []string{"admin"},
		Title:   "Manage Items",
		Story:   "As an admin, I want to manage items so that inventory stays accurate.",
		Cadence: "daily",
	}
	actSpec := &workflows.Spec{
		ID:    "ADMIN-02",
		Roles: []string{"admin"},
		Title: "Archive Item",
		Story: "As an admin, I want to archive items so that lists stay focused.",
	}

	res, err := NewResource(ResourceConfig[workflowTestItem]{
		Prefix:    "/items",
		Namespace: "items",
		Title:     "Items",
		Scope:     func(r *http.Request, db *gorm.DB) *gorm.DB { return db },
		Authorize: func(r *http.Request, op Operation, obj *workflowTestItem) bool { return true },
		CSRFToken: func(context.Context) string { return "tok" },
		Fields:    []Field{{Name: "Title", InList: true, InDetail: true, Required: true}},
		Workflow:  resSpec,
		Actions: []Action[workflowTestItem]{
			{
				Name:     "archive",
				Run:      func(context.Context, *gorm.DB, *workflowTestItem) error { return nil },
				Workflow: actSpec,
			},
			{
				Name:       "reindex",
				Collection: true,
				Run:        func(context.Context, *gorm.DB, *workflowTestItem) error { return nil },
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mutating original specs must not affect resource routes.
	resSpec.ID = "MUTATED"
	actSpec.ID = "MUTATED"

	routes := res.Routes()
	if len(routes) == 0 {
		t.Fatal("expected generated resource routes")
	}

	seen := map[string]bool{}
	for _, rt := range routes {
		seen[rt.Name] = true
		if rt.Workflow == nil {
			t.Fatalf("route %s missing Workflow metadata", rt.Name)
		}
		wantID := "ADMIN-01"
		if rt.Name == "items:action:archive" {
			wantID = "ADMIN-02"
		}
		if rt.Workflow.ID != wantID {
			t.Errorf("route %s workflow ID = %q, want %q", rt.Name, rt.Workflow.ID, wantID)
		}
		if rt.Workflow.Method != rt.Method || rt.Workflow.Path != rt.Path {
			t.Errorf("route %s workflow method/path = %s %s, want %s %s", rt.Name, rt.Workflow.Method, rt.Workflow.Path, rt.Method, rt.Path)
		}
		if rt.Workflow.RouteName != rt.Name {
			t.Errorf("route %s workflow route_name = %q, want %q", rt.Name, rt.Workflow.RouteName, rt.Name)
		}
	}

	for _, name := range []string{"items:list", "items:create", "items:detail", "items:update", "items:delete", "items:action:archive", "items:action:reindex"} {
		if !seen[name] {
			t.Errorf("expected route %q in resource routes", name)
		}
	}

	cfg := res.Config()
	if cfg.Workflow == nil || cfg.Workflow.ID != "ADMIN-01" {
		t.Fatalf("Config().Workflow = %+v", cfg.Workflow)
	}
	if len(cfg.Actions) != 2 || cfg.Actions[0].Workflow == nil || cfg.Actions[0].Workflow.ID != "ADMIN-02" {
		t.Fatalf("Config().Actions workflows = %+v", cfg.Actions)
	}
}
