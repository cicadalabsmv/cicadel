package accounts

import (
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// TestHasModulePermsUsesTheOwningApp: app names may contain underscores, so a
// grant on an app named blog_extra must not count as a permission in blog.
func TestHasModulePermsUsesTheOwningApp(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := s.SyncPermissions(ctx, "blog", []string{"blog_post"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncPermissions(ctx, "blog_extra", []string{"blog_extra_item"}, nil); err != nil {
		t.Fatal(err)
	}
	extra, err := s.Create(ctx, "extra-editor", "extra-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(ctx, extra.ID, "blog_extra_item.view"); err != nil {
		t.Fatal(err)
	}
	check := func(u User, module string, want bool) {
		t.Helper()
		if got, err := u.HasModulePerms(ctx, s, module); err != nil || got != want {
			t.Fatalf("%s HasModulePerms(%q) = %v, %v; want %v", u.Username, module, got, err, want)
		}
	}
	check(extra, "blog_extra", true)
	check(extra, "blog", false)
	blogger, err := s.Create(ctx, "blogger", "blogger-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(ctx, blogger.ID, "blog_post.change"); err != nil {
		t.Fatal(err)
	}
	check(blogger, "blog", true)
	check(blogger, "blog_extra", false)
	// Dotted application permissions keep matching their module prefix.
	dotted, err := s.Create(ctx, "publisher", "publisher-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(ctx, dotted.ID, "blog.publish"); err != nil {
		t.Fatal(err)
	}
	check(dotted, "blog", true)
}
