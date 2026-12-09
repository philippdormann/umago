package segments

import (
	"context"
	"errors"
	"testing"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/stats"
)

func TestSegmentCRUD(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := New(db)
	conds := stats.Conditions{
		{Dim: "ref", Op: stats.OpIs, Values: []string{"google.com", "news.example.org"}},
		{Dim: "country", Op: stats.OpIsNot, Values: []string{"US"}},
	}

	mine, err := s.Create(ctx, "site_1", "user_a", "My visitors", ScopeUser, conds)
	if err != nil {
		t.Fatal(err)
	}
	if mine.UserID != "user_a" || mine.Scope != ScopeUser || len(mine.Conditions) != 2 || mine.ID == "" {
		t.Fatalf("created personal: %+v", mine)
	}
	shared, err := s.Create(ctx, "site_1", "user_a", "Everyone", ScopeSite, conds)
	if err != nil {
		t.Fatal(err)
	}
	if shared.UserID != "" {
		t.Fatalf("site-wide segment must have no owner: %+v", shared)
	}
	if _, err := s.Create(ctx, "site_1", "user_b", "Their visitors", ScopeUser, conds); err != nil {
		t.Fatal(err)
	}

	list, err := s.List(ctx, "site_1", "user_a")
	if err != nil || len(list) != 2 {
		t.Fatalf("list for user_a: %+v %v", list, err)
	}
	listB, err := s.List(ctx, "site_1", "user_b")
	if err != nil || len(listB) != 2 {
		t.Fatalf("list for user_b: %+v %v", listB, err)
	}
	foundShared, foundB := false, false
	for _, seg := range listB {
		if seg.ID == shared.ID {
			foundShared = true
		}
		if seg.Name == "Their visitors" {
			foundB = true
		}
		if seg.ID == mine.ID {
			t.Fatal("user_b must not see user_a's personal segment")
		}
	}
	if !foundShared || !foundB {
		t.Fatalf("site-wide and personal mix: %+v", listB)
	}

	got, err := s.Get(ctx, "site_1", mine.ID)
	if err != nil || got.Conditions[0].Op != stats.OpIs || len(got.Conditions[0].Values) != 2 {
		t.Fatalf("get: %+v %v", got, err)
	}
	updated, err := s.Update(ctx, "site_1", mine.ID, "Renamed", stats.Conditions{{Dim: "browser", Op: stats.OpContains, Values: []string{"Chrome", "Safari"}}})
	if err != nil || updated.Name != "Renamed" || updated.Scope != ScopeUser || updated.Conditions[0].Op != stats.OpContains {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if got, _ := s.Get(ctx, "site_1", mine.ID); got.Name != "Renamed" || len(got.Conditions) != 1 {
		t.Fatalf("persisted update: %+v", got)
	}
	if err := s.Delete(ctx, "site_1", mine.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "site_1", mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted segment should be gone: %v", err)
	}
}

func TestSegmentValidation(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := New(db)
	good := stats.Conditions{{Dim: "ref", Op: stats.OpIs, Values: []string{"google.com"}}}
	for _, c := range []struct {
		name, scope string
		conditions  stats.Conditions
	}{
		{"", ScopeUser, good},
		{"Name", "global", good},
		{"Name", ScopeUser, nil},
		{"Name", ScopeUser, stats.Conditions{{Dim: "not_a_dim", Op: stats.OpIs, Values: []string{"x"}}}},
		{"Name", ScopeUser, stats.Conditions{{Dim: "ref", Op: "drop table", Values: []string{"x"}}}},
	} {
		if _, err := s.Create(ctx, "site_1", "user_a", c.name, c.scope, c.conditions); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q/%q: expected invalid, got %v", c.name, c.scope, err)
		}
	}
	if _, err := s.Create(ctx, "site_1", "user_a", "Dup", ScopeUser, good); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "site_1", "user_a", "Dup", ScopeUser, good); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate name: %v", err)
	}
	if err := s.Delete(ctx, "site_1", "seg_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete: %v", err)
	}
}
