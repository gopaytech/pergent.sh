package lease_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
)

func TestTermEndsAtItsDeadline(t *testing.T) {
	term := lease.NewTerm("a", 7, time.Now(), 30*time.Millisecond)
	if err := term.Err(); err != nil {
		t.Fatalf("a new term: %v", err)
	}
	if term.Holder() != "a" {
		t.Fatalf("holder: %q", term.Holder())
	}
	if term.Generation() != 7 {
		t.Fatalf("generation: %d", term.Generation())
	}
	select {
	case <-term.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the term never ended")
	}
	term.Renewed(time.Now())
	if !errors.Is(term.Err(), lease.ErrNotLeader) {
		t.Fatal("a renew brought an ended term back")
	}
}

// The answer to a renew that was sent long ago must not give a full life.
func TestTermCountsFromTheSend(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now().Add(-time.Hour), time.Minute)
	if !errors.Is(term.Err(), lease.ErrNotLeader) {
		t.Fatal("the term counted from now")
	}
	select {
	case <-term.Done():
	default:
		t.Fatal("a passed deadline did not end the term")
	}
}

func TestWithoutCancelKeepsTheTerm(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	ctx, cancel := context.WithCancel(lease.With(context.Background(), term))
	cancel()
	if lease.From(context.WithoutCancel(ctx)) != term {
		t.Fatal("the term is gone")
	}
	if lease.Check(lease.Without(ctx)) != nil || lease.From(lease.Without(ctx)) != nil {
		t.Fatal("Without kept the term")
	}
}

func TestCheckWithNoTermIsNil(t *testing.T) {
	if err := lease.Check(context.Background()); err != nil {
		t.Fatalf("no term: %v", err)
	}
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	term.End()
	if !errors.Is(lease.Check(lease.With(context.Background(), term)), lease.ErrNotLeader) {
		t.Fatal("an ended term passed the check")
	}
}

func TestEndTwiceIsSafe(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), time.Minute)
	term.End()
	term.End()
	select {
	case <-term.Done():
	default:
		t.Fatal("Done is open")
	}
}

// A renew moves the deadline: the timer of the old deadline must not end it.
func TestRenewedTermSurvivesTheOldTimer(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), 60*time.Millisecond)
	for range 5 {
		time.Sleep(30 * time.Millisecond)
		term.Renewed(time.Now())
	}
	if err := term.Err(); err != nil {
		t.Fatalf("a renewed term ended: %v", err)
	}
	select {
	case <-term.Done():
		t.Fatal("the old timer ended a renewed term")
	default:
	}
	term.End()
}

func TestTermRaces(t *testing.T) {
	term := lease.NewTerm("a", 1, time.Now(), 5*time.Millisecond)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				term.Renewed(time.Now())
				_ = term.Err()
			}
			term.End()
		}()
	}
	wg.Wait()
	if !errors.Is(term.Err(), lease.ErrNotLeader) {
		t.Fatal("the term is not ended")
	}
}
