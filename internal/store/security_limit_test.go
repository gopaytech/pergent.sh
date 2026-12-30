package store

import "testing"

func TestSecurityMaxRunning(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if n, err := s.SecurityMaxRunning(ctx); err != nil || n != 0 {
		t.Fatalf("new store: %d, %v; want 0", n, err)
	}
	if _, _, err := s.SetSecurityScansEnabled(ctx, false, switchOffMessage, t0); err != nil {
		t.Fatal(err)
	}
	before := 0
	for _, n := range []int{3, 3, 20, 0} {
		got, err := s.SetSecurityMaxRunning(ctx, n, t0)
		if err != nil || got != before {
			t.Fatalf("Set(%d) = %d, %v; want before %d", n, got, err, before)
		}
		if got, err := s.SecurityMaxRunning(ctx); err != nil || got != n {
			t.Fatalf("read after Set(%d) = %d, %v", n, got, err)
		}
		before = n
	}
	if on, err := s.SecurityScansEnabled(ctx); err != nil || on {
		t.Errorf("the switch after the limit was saved = %v, %v; want it still off", on, err)
	}
	if _, err := s.SetSecurityMaxRunning(ctx, 21, t0); err == nil {
		t.Error("Set(21) = nil error, want the column's check to refuse it")
	}
}
