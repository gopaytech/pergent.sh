package store

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// listen runs Listen on s until the test ends and gives what it hears. It
// returns once the listener is ready. The test ends only after Listen
// returned: an open listener would block the reset of the database.
func listen(t *testing.T, s *Store) (heard <-chan Signal, ended <-chan error) {
	t.Helper()
	listenCtx, cancel := context.WithCancel(ctx)
	signals := make(chan Signal, 16)
	result := make(chan error, 1)
	ready := make(chan struct{})
	done := make(chan struct{})
	var readied atomic.Int32
	go func() {
		defer close(done)
		result <- s.Listen(listenCtx, func() {
			if readied.Add(1) == 1 {
				close(ready)
			} else {
				t.Error("Listen called ready twice")
			}
		}, func(sig Signal) {
			select {
			case signals <- sig:
			case <-listenCtx.Done():
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Listen ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen was not ready in time")
	}
	return signals, result
}

// wantHeard fails the test unless the next signal heard is want.
func wantHeard(t *testing.T, heard <-chan Signal, want Signal) {
	t.Helper()
	select {
	case got := <-heard:
		if got != want {
			t.Fatalf("heard %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("heard nothing, want %+v", want)
	}
}

// listenerPID gives the backend of the one listener on the database of s.
func listenerPID(t *testing.T, s *Store) int32 {
	t.Helper()
	var pid int32
	err := s.pool.QueryRow(ctx, `SELECT pid FROM pg_stat_activity
		WHERE datname = current_database() AND query = 'LISTEN pergent_sh'`).Scan(&pid)
	if err != nil {
		t.Fatalf("find the listener: %v", err)
	}
	return pid
}

func TestNotifyReachesEveryListener(t *testing.T) {
	t.Parallel()
	a, b := twoStores(t)
	heardA, _ := listen(t, a)
	heardB, _ := listen(t, b)

	want := Signal{Kind: SignalReconcileSoon, Instance: "main", Project: "acme/widgets", From: "pod-a"}
	if err := a.Notify(ctx, want); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	wantHeard(t, heardA, want)
	wantHeard(t, heardB, want)
}

// A request about many repositories is one statement. Each signal comes as a
// message of its own, whatever a path has in it.
func TestNotifySendsManySignals(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	var want []Signal
	for _, project := range []string{"acme/widgets", `acme/a "b",{c}\d`, "NULL", ""} {
		want = append(want, Signal{Kind: SignalRecheck, Instance: "main", Project: project, From: "pod-a"})
	}
	if err := s.Notify(ctx, want...); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if got := heardUntilMarker(t, s, heard, "many"); !slices.Equal(got, want) {
		t.Errorf("heard %+v, want %+v", got, want)
	}
}

// [no database]
func TestNotifyWithoutSignalsAsksNothing(t *testing.T) {
	t.Parallel()
	if err := (&Store{}).Notify(ctx); err != nil {
		t.Errorf("Notify = %v, want nil", err)
	}
}

func TestNotifyInATransactionWaitsForTheCommit(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `SELECT pg_notify('pergent_sh', '{"kind":"config"}')`); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-heard:
		t.Fatalf("heard %+v before the commit", got)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantHeard(t, heard, Signal{Kind: SignalConfig})
}

func TestListenSkipsAPayloadItCantRead(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	for _, payload := range []string{"not json", `{"kind":"later_release"}`, `{"kind":"config"}`} {
		if _, err := s.pool.Exec(ctx, `SELECT pg_notify('pergent_sh', $1)`, payload); err != nil {
			t.Fatal(err)
		}
	}
	// The caller ignores a kind it does not know: a newer release may send it.
	wantHeard(t, heard, Signal{Kind: "later_release"})
	wantHeard(t, heard, Signal{Kind: SignalConfig})
}

func TestListenEndsWhenItsConnectionDies(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	_, ended := listen(t, s)

	if _, err := s.pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, listenerPID(t, s)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("Listen = nil, want an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Listen went on without its connection")
	}
}

// Not parallel: it changes listenIdle.
func TestListenOutlivesQuietTime(t *testing.T) {
	old := listenIdle
	listenIdle = 50 * time.Millisecond
	// Added first, so it runs after the listener stopped.
	t.Cleanup(func() { listenIdle = old })
	s := newStore(t)
	heard, ended := listen(t, s)

	select {
	case err := <-ended:
		t.Fatalf("Listen ended in quiet time: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	want := Signal{Kind: SignalWake, Loop: LoopEngine}
	if err := s.Notify(ctx, want); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	wantHeard(t, heard, want)
}

// silentServer speaks enough of the protocol of Postgres for a pool. It never
// answers a LISTEN, nor, with noHello, the start of any connection but the first.
func silentServer(t *testing.T, noHello bool) (url string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	serve := func(conn net.Conn, hello bool) {
		defer conn.Close()
		server := pgproto3.NewBackend(conn, conn)
		msg, err := server.ReceiveStartupMessage()
		if err != nil {
			return
		}
		if _, ok := msg.(*pgproto3.StartupMessage); !ok {
			return // it asks to cancel a statement
		}
		if hello {
			server.Send(&pgproto3.AuthenticationOk{})
			server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		}
		for server.Flush() == nil {
			msg, err := server.Receive()
			if err != nil {
				return
			}
			if q, ok := msg.(*pgproto3.Query); ok && !strings.HasPrefix(q.String, "LISTEN") {
				server.Send(&pgproto3.EmptyQueryResponse{})
				server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			}
		}
	}
	go func() {
		for first := true; ; first = false {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn, first || !noHello)
		}
	}()
	return "postgres://test@" + ln.Addr().String() + "/test?sslmode=disable"
}

// A server or a pooler that takes the connection and then says nothing must not
// keep this pod deaf until TCP gives up. Not parallel: it changes the limits.
// [no database]
func TestListenGivesUpOnASilentServer(t *testing.T) {
	oldConnect, oldPing := listenConnectTimeout, listenPingTimeout
	listenConnectTimeout, listenPingTimeout = 200*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { listenConnectTimeout, listenPingTimeout = oldConnect, oldPing })
	for name, noHello := range map[string]bool{"connect": true, "LISTEN": false} {
		t.Run(name, func(t *testing.T) {
			s, err := Open(ctx, silentServer(t, noHello))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			listenCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				ended <- s.Listen(listenCtx, func() { t.Error("Listen called ready") }, func(Signal) {})
			}()
			select {
			case err := <-ended:
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "store: listen: ") {
					t.Errorf("Listen = %v, want that its time was over", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("Listen still waits for the server")
				cancel()
				<-ended
			}
		})
	}
}

func TestListenEndsWithItsContext(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	listenCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	ended := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ended <- s.Listen(listenCtx, func() { close(ready) }, func(Signal) {})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
	case err := <-ended:
		t.Fatalf("Listen ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen was not ready in time")
	}
	pid := listenerPID(t, s)

	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Listen = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Listen did not end with its context")
	}
	// The server ends the backend shortly after the client closes.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the connection of the listener is still open")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// heardUntilMarker sends a marker and gives what was heard before it.
// Signals arrive in the order of their commits, so these are all the signals
// of the writes that ended before the call.
func heardUntilMarker(t *testing.T, s *Store, heard <-chan Signal, mark string) []Signal {
	t.Helper()
	marker := Signal{Kind: SignalWake, From: mark}
	if err := s.Notify(ctx, marker); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	var out []Signal
	for {
		select {
		case got := <-heard:
			if got == marker {
				return out
			}
			out = append(out, got)
		case <-time.After(5 * time.Second):
			t.Fatalf("the marker %q was not heard", mark)
		}
	}
}

// Every write of what a pod keeps in memory tells all pods.
func TestConfigWritesSendTheSignal(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	heard, _ := listen(t, s)

	var model LLMModel
	var team Team
	var steps []struct {
		name  string
		write func() error
	}
	step := func(name string, write func() error) {
		steps = append(steps, struct {
			name  string
			write func() error
		}{name, write})
	}
	step("CreateInstance", func() error {
		return s.CreateInstance(ctx, InstanceRow{Name: "lab", Platform: "gitlab", URL: "https://gitlab.example.com"},
			map[string][]byte{"review_token": []byte("sealed")}, t0)
	})
	step("UpdateInstance", func() error {
		_, err := s.UpdateInstance(ctx, "lab", nil, map[string][]byte{"review_token": []byte("sealed-2")}, t0)
		return err
	})
	step("SetInstanceTrustMode", func() error {
		_, err := s.SetInstanceTrustMode(ctx, "lab", "on")
		return err
	})
	step("MarkInstanceRemoving", func() error {
		_, err := s.MarkInstanceRemoving(ctx, "lab")
		return err
	})
	step("DeleteInstance", func() error { return s.DeleteInstance(ctx, "lab") })
	step("CreateLLMModel", func() (err error) {
		model, err = s.CreateLLMModel(ctx, LLMModel{Provider: "anthropic", Model: "m"}, t0)
		return err
	})
	// The only entry is the default, which may go only when the config
	// file's llm: block shadows it.
	step("DeleteLLMModel", func() error { return s.DeleteLLMModel(ctx, model.ID, true) })
	step("CreateTeam", func() (err error) {
		team, err = s.CreateTeam(ctx, "payments", t0)
		return err
	})
	step("CreateTeamModel", func() error {
		_, err := s.CreateTeamModel(ctx, TeamModel{TeamID: team.ID, Name: "theirs", Provider: "anthropic", Model: "m"}, t0)
		return err
	})
	step("UpdateTeam", func() error {
		_, err := s.UpdateTeam(ctx, team.ID, func(tm *Team) error { tm.Name = "billing"; return nil })
		return err
	})
	step("CreateLibrarySkill", func() error {
		_, err := s.CreateLibrarySkill(ctx, GlobalLibrary, NewSkill{Name: "review", Content: "Review.", At: t0})
		return err
	})
	step("CreateLibrarySkill of a team", func() error {
		_, err := s.CreateLibrarySkill(ctx, TeamLibrary(team.ID), NewSkill{Name: "ours", Content: "Ours.", At: t0})
		return err
	})
	step("DeleteTeam", func() error {
		_, err := s.DeleteTeam(ctx, team.ID, nil)
		return err
	})
	step("CreateRuleSet", func() error { return s.CreateRuleSet(ctx, "style", "Be short.", t0) })
	step("PutRepoDefaults", func() error { return s.PutRepoDefaults(ctx, RepoDefaults{}) })
	step("UpsertDashboardRepo", func() error {
		return s.UpsertDashboardRepo(ctx, DashboardRepo{Instance: "main", Project: "acme/widgets"})
	})
	// A write of several tables sends the message once, so the steps above
	// can't show that each table has its trigger. A statement that changes no
	// row fires it too.
	for _, table := range []string{"instances", "instance_secrets", "llm_models", "team_models", "teams", "team_repos",
		"library_skills", "team_skills", "rule_sets", "repo_defaults", "dashboard_repos"} {
		step("a delete on "+table, func() error {
			_, err := s.pool.Exec(ctx, `DELETE FROM `+table+` WHERE false`)
			return err
		})
	}

	for _, st := range steps {
		if err := st.write(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		got := heardUntilMarker(t, s, heard, st.name)
		if len(got) == 0 {
			t.Errorf("%s sent no signal", st.name)
		}
		for _, sig := range got {
			if sig != (Signal{Kind: SignalConfig}) {
				t.Errorf("%s sent %+v", st.name, sig)
			}
		}
	}
}

// The writes an idle install makes again and again must not reload every pod.
func TestOtherWritesSendNoConfigSignal(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	generation, ok, err := s.AcquireLease(ctx, "pod-a", time.Minute)
	if err != nil || !ok {
		t.Fatalf("AcquireLease = %v, %v", ok, err)
	}
	heard, _ := listen(t, s)

	if ok, err := s.RenewLease(ctx, "pod-a", generation, time.Minute); err != nil || !ok {
		t.Fatalf("RenewLease = %v, %v", ok, err)
	}
	if _, ok, err := s.ClaimSecurityScan(ctx, 5, t0, t0.Add(time.Hour)); err != nil || ok {
		t.Fatalf("ClaimSecurityScan = %v, %v; want nothing queued", ok, err)
	}
	if err := s.AddCIEvent(ctx, CIEvent{Instance: "main", Project: "acme/widgets", Head: "abc"}); err != nil {
		t.Fatal(err)
	}
	for _, sig := range heardUntilMarker(t, s, heard, "idle") {
		if sig.Kind == SignalConfig {
			t.Errorf("heard %+v", sig)
		}
	}
}
