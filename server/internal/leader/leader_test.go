package leader

import (
	"context"
	"testing"

	"github.com/philippdormann/umago/server/internal/database"
)

func TestLeaseSingleLeader(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	a := New(db, "instance-a")
	b := New(db, "instance-b")

	ok, err := a.Acquire(ctx)
	if err != nil || !ok || !a.IsLeader() {
		t.Fatalf("a acquire = %v, %v", ok, err)
	}
	ok, err = b.Acquire(ctx)
	if err != nil || ok || b.IsLeader() {
		t.Fatalf("b acquire while a holds = %v, %v", ok, err)
	}
	// Holder can renew.
	ok, _ = a.Acquire(ctx)
	if !ok {
		t.Fatal("a renew failed")
	}
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	ok, err = b.Acquire(ctx)
	if err != nil || !ok || !b.IsLeader() {
		t.Fatalf("b acquire after release = %v, %v", ok, err)
	}
	// Releasing someone else's lease is a no-op for the holder.
	_ = a.Release(ctx)
	if !b.IsLeader() {
		t.Fatal("b lost leadership to a stale release")
	}
	ok, _ = b.Acquire(ctx)
	if !ok {
		t.Fatal("b should still hold the lease after a's stale release")
	}
}
