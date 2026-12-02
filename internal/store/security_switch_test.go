package store

import (
	"testing"
	"time"
)

const switchOffMessage = "Security scans are disabled. Ask your administrator to enable them."

func TestSecurityScansEnabledDefault(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	on, err := s.SecurityScansEnabled(ctx)
	if err != nil || !on {
		t.Fatalf("new store: %v, %v; want true", on, err)
	}
}

func TestSetSecurityScansEnabled(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	steps := []struct {
		on, changed bool
	}{{false, true}, {false, false}, {true, true}}
	for i, st := range steps {
		changed, failed, err := s.SetSecurityScansEnabled(ctx, st.on, switchOffMessage, t0)
		if err != nil || changed != st.changed || failed != 0 {
			t.Fatalf("step %d Set(%v) = %v, %d, %v; want changed %v, failed 0", i, st.on, changed, failed, err, st.changed)
		}
		if got, err := s.SecurityScansEnabled(ctx); err != nil || got != st.on {
			t.Fatalf("step %d read = %v, %v; want %v", i, got, err, st.on)
		}
	}
}

// Turning the switch off fails the queued scans and leaves a running one.
func TestSetSecurityScansOffFailsQueued(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	b := queueSecurity(t, s, scanRequest("main", "acme/widgets"), t0)
	a := queueSecurity(t, s, scanRequest("main", "acme/gadgets"), t0.Add(time.Minute))
	if sc, ok, err := s.ClaimSecurityScan(ctx, 1, t0.Add(time.Hour), t0.Add(4*time.Hour)); err != nil || !ok || sc.ID != b.ID {
		t.Fatalf("claim = %+v, %v, %v; want the oldest", sc, ok, err)
	}

	now := t0.Add(2 * time.Hour)
	changed, failed, err := s.SetSecurityScansEnabled(ctx, false, switchOffMessage, now)
	if err != nil || !changed || failed != 1 {
		t.Fatalf("Set(false) = %v, %d, %v; want changed, 1 failed", changed, failed, err)
	}
	gotA, err := s.SecurityScan(ctx, a.ID)
	if err != nil || gotA.State != SecurityFailed || gotA.Reason != switchOffMessage ||
		gotA.FinishedAt == nil || !gotA.FinishedAt.Equal(now) {
		t.Errorf("queued scan = %+v, %v; want failed with the reason and finished_at", gotA, err)
	}
	gotB, err := s.SecurityScan(ctx, b.ID)
	if err != nil || gotB.State != SecurityRunning {
		t.Errorf("running scan = %+v, %v; want running", gotB, err)
	}

	changed, failed, err = s.SetSecurityScansEnabled(ctx, true, switchOffMessage, now)
	if err != nil || !changed || failed != 0 {
		t.Fatalf("Set(true) = %v, %d, %v; want changed, 0 failed", changed, failed, err)
	}
}
