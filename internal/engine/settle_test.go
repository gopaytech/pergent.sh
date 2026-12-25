package engine

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

// unsettled names what a reconcile would change, by the lists of the database
// alone. [no database]
func TestUnsettled(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	on := func(project string) settings.Effective {
		return settings.Effective{Platform: config.PlatformGitLab, Instance: testInstance, Project: project}
	}
	onGitHub := func(project string) settings.Effective {
		return settings.Effective{Platform: config.PlatformGitHub, Instance: testInstance, Project: project}
	}
	row := func(id int64, project string, reviewFrom *time.Time) store.Project {
		return store.Project{Instance: testInstance, ProjectID: id, Path: project, HookID: 11, DeployTokenID: 12, ReviewFrom: reviewFrom}
	}
	without := func(p store.Project, hook, token bool) store.Project {
		if hook {
			p.HookID = 0
		}
		if token {
			p.DeployTokenID = 0
		}
		return p
	}
	paused := map[repoKey]bool{keyOf(testInstance, testProjectPath): true}
	widgets := RepoKey{Instance: testInstance, Project: testProjectPath}
	for name, tc := range map[string]struct {
		on       []settings.Effective
		paused   map[repoKey]bool
		stored   []store.Project
		removing []string
		want     []RepoKey
	}{
		"on, no stored project":           {on: []settings.Effective{on(testProjectPath)}, want: []RepoKey{widgets}},
		"on, stored":                      {on: []settings.Effective{on(testProjectPath)}, stored: []store.Project{row(7, testProjectPath, &from)}},
		"on, stored in other letter case": {on: []settings.Effective{on("ACME/Widgets")}, stored: []store.Project{row(7, testProjectPath, &from)}},
		"on, stored on another instance only": {
			on:     []settings.Effective{{Instance: "other", Project: testProjectPath}, on(testProjectPath)},
			stored: []store.Project{row(7, testProjectPath, &from)},
			want:   []RepoKey{{Instance: "other", Project: testProjectPath}},
		},
		"resumed": {on: []settings.Effective{on(testProjectPath)}, stored: []store.Project{row(7, testProjectPath, nil)}, want: []RepoKey{widgets}},
		"on, GitLab without a webhook": {on: []settings.Effective{on(testProjectPath)},
			stored: []store.Project{without(row(7, testProjectPath, &from), true, false)}, want: []RepoKey{widgets}},
		"on, GitLab without a deploy token": {on: []settings.Effective{on(testProjectPath)},
			stored: []store.Project{without(row(7, testProjectPath, &from), false, true)}, want: []RepoKey{widgets}},
		"on, GitHub, which has neither": {on: []settings.Effective{onGitHub(testProjectPath)},
			stored: []store.Project{without(row(7, testProjectPath, &from), true, true)}},
		"paused, still checked":                {paused: paused, stored: []store.Project{row(7, testProjectPath, &from)}, want: []RepoKey{widgets}},
		"paused, still checked, in other case": {paused: paused, stored: []store.Project{row(7, "ACME/Widgets", &from)}, want: []RepoKey{{Instance: testInstance, Project: "ACME/Widgets"}}},
		"paused, not checked":                  {paused: paused, stored: []store.Project{row(7, testProjectPath, nil)}},
		"paused, never stored":                 {paused: paused},
		"off, stored":                          {stored: []store.Project{row(7, testProjectPath, &from)}, want: []RepoKey{widgets}},
		"off, stored, not checked":             {stored: []store.Project{row(7, testProjectPath, nil)}, want: []RepoKey{widgets}},
		"off, stored twice":                    {stored: []store.Project{row(7, testProjectPath, &from), row(9, "acme/Widgets", &from)}, want: []RepoKey{widgets}},
		"an instance being removed":            {removing: []string{"lab"}, want: []RepoKey{{Instance: "lab"}}},
		"an instance being removed, with repositories": {
			on:       []settings.Effective{{Instance: "lab", Project: "acme/new"}},
			paused:   map[repoKey]bool{keyOf("lab", "acme/paused"): true},
			stored:   []store.Project{{Instance: "lab", ProjectID: 4, Path: "acme/gadgets"}, {Instance: "lab", ProjectID: 5, Path: "acme/paused", ReviewFrom: &from}},
			removing: []string{"lab"},
			want:     []RepoKey{{Instance: "lab"}},
		},
		"nothing": {},
	} {
		if got := unsettled(tc.on, tc.paused, tc.stored, tc.removing); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// What can't be settled is asked for once an hour, and each repository on its
// own. [no database]
func TestSettleAsksAgainAfterAnHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	e := signalEngine(t, "a", &now)
	widgets, gadgets := RepoKey{testInstance, testProjectPath}, RepoKey{testInstance, "acme/gadgets"}
	start := now
	for _, step := range []struct {
		after time.Duration
		keys  []RepoKey
		want  []RepoKey
	}{
		{0, []RepoKey{widgets}, []RepoKey{widgets}},
		{settleInterval, []RepoKey{{testInstance, "ACME/Widgets"}, gadgets}, []RepoKey{gadgets}},
		{settleAgain - time.Second, []RepoKey{widgets, gadgets}, nil},
		{settleAgain, []RepoKey{widgets, gadgets}, []RepoKey{widgets}},
		{3 * settleAgain, nil, nil},
		// The clock went back: a time to come must not hold it up.
		{-24 * time.Hour, []RepoKey{widgets}, []RepoKey{widgets}},
	} {
		now = start.Add(step.after)
		e.askUnsettled(step.keys)
		if got := e.takeSoonKeys(); !slices.Equal(got, step.want) {
			t.Errorf("after %v: asked for %v, want %v", step.after, got, step.want)
		}
		if step.keys == nil && len(e.settleTried) != 0 {
			t.Errorf("after %v: still remembers %v", step.after, e.settleTried)
		}
	}
}

// A repository of an instance that this pod is not connected to yet can't be set
// up, so it is not asked for and does not use up its try. An instance being
// removed, and one that is gone, need no connection. [no database]
func TestSettleWaitsForTheConnection(t *testing.T) {
	t.Parallel()
	e, _ := ciEngine()
	e.Platforms = syncmap.New(map[string]Platform{testInstance: {Kind: config.PlatformGitLab}})
	e.Instances = instances.New(e.Config, nil, nil)
	for name, removing := range map[string]bool{"lab": false, "old": true} {
		e.Instances.Put(instances.Instance{Name: name, Platform: config.PlatformGitLab, Source: instances.SourceDashboard, Removing: removing})
	}
	lab := RepoKey{"lab", "acme/gadgets"}
	keys := []RepoKey{lab, {Instance: "old"}, {"gone", "acme/tools"}, {testInstance, testProjectPath}}

	e.askUnsettled(keys)

	wantAsked(t, e, "wake reconcile", "reconcile old ", "reconcile gone acme/tools", "reconcile "+testInstance+" "+testProjectPath)
	if at, tried := e.settleTried[keyOf(lab.Instance, lab.Project)]; tried {
		t.Errorf("the try of lab is used up at %v", at)
	}
	e.takeSoonKeys()

	e.Platforms.Set("lab", Platform{Kind: config.PlatformGitLab})
	e.askUnsettled(keys)

	if got := e.takeSoonKeys(); !slices.Equal(got, []RepoKey{lab}) {
		t.Errorf("asked for %v once lab is connected, want %v", got, lab)
	}
}

// A repository that waits for its reconcile already does not use up its try of the
// hour: if that reconcile fails, the next settle asks again. [no database]
func TestSettleLeavesWhatIsAskedForAlready(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	e := signalEngine(t, "a", &now)
	widgets := []RepoKey{{testInstance, testProjectPath}}
	e.ReconcileSoon(testInstance, "ACME/Widgets")

	e.askUnsettled(widgets)

	if got := e.takeSoonKeys(); len(got) != 1 || len(e.settleTried) != 0 {
		t.Fatalf("asked for %v, tried %v; want one request and no try", got, e.settleTried)
	}
	e.askUnsettled(widgets)
	if got := e.takeSoonKeys(); !slices.Equal(got, widgets) {
		t.Errorf("asked for %v after the failed reconcile, want %v", got, widgets)
	}
}

// Run settles at its interval, and at once when WakeAll asks for it. Not
// parallel: it changes a package variable. [no database]
func TestSettleRunsInTheLoop(t *testing.T) {
	if settleInterval != 5*time.Minute {
		t.Errorf("settleInterval = %v, want 5m", settleInterval)
	}
	for _, tc := range []struct {
		name     string
		interval time.Duration
		ask      func(*Engine)
		want     int
	}{
		{"at the interval", 20 * time.Millisecond, func(*Engine) {}, 2},
		{"for WakeAll", time.Hour, (*Engine).WakeAll, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := settleInterval
			settleInterval = tc.interval
			t.Cleanup(func() { settleInterval = old })
			e, _ := ciEngine()
			logs := &lockedWriter{}
			e.Log = slog.New(slog.NewTextHandler(logs, nil))
			e.Store = closedStore(t)
			e.Instances = instances.New(e.Config, e.Store, nil)
			ctx, _, cancel := testTerm(t)
			e.StartTerm(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				e.Run(ctx)
			}()
			defer func() { cancel(); <-done }()

			tc.ask(e)

			tries := func() int { return strings.Count(logs.String(), "couldn't look for lost requests") }
			for deadline := time.Now().Add(30 * time.Second); tries() < tc.want; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("settled %d times, want %d:\n%s", tries(), tc.want, logs.String())
				}
			}
		})
	}
}

// A term that skips the full reconcile settles once after its first pass. With
// terms that end every few minutes, the ticker never comes. [no database]
func TestATermThatSkipsTheReconcileSettles(t *testing.T) {
	t.Parallel()
	e, _ := ciEngine()
	logs := &lockedWriter{}
	e.Log = slog.New(slog.NewTextHandler(logs, nil))
	e.Store = justReconciledStore(t)
	e.Instances = instances.New(e.Config, e.Store, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
	defer func() { cancel(); <-done }()

	settled := func() int { return strings.Index(logs.String(), "couldn't look for lost requests") }
	for deadline := time.Now().Add(30 * time.Second); settled() < 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the term did not settle:\n%s", logs.String())
		}
	}

	if pass := strings.Index(logs.String(), "dispatch failed"); pass < 0 || pass > settled() {
		t.Errorf("the first pass is at %d of the log and settle at %d; want the pass first:\n%s", pass, settled(), logs.String())
	}
	if strings.Contains(logs.String(), "reconcile failed") {
		t.Errorf("the term did the full reconcile, so the test proves nothing:\n%s", logs.String())
	}
}

// justReconciledStore is a store whose database knows one thing: the last full
// reconcile finished a minute ago. Every other statement fails.
func justReconciledStore(t *testing.T) *store.Store {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	column := func(format int16) *pgproto3.RowDescription {
		return &pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
			{Name: []byte("ago"), DataTypeOID: pgtype.Float8OID, DataTypeSize: 8, TypeModifier: -1, Format: format}}}
	}
	minute := binary.BigEndian.AppendUint64(nil, math.Float64bits(60))
	serve := func(conn net.Conn) {
		defer conn.Close()
		server := pgproto3.NewBackend(conn, conn)
		if msg, err := server.ReceiveStartupMessage(); err != nil {
			return
		} else if _, ok := msg.(*pgproto3.StartupMessage); !ok {
			return // it asks to cancel a statement
		}
		server.Send(&pgproto3.AuthenticationOk{})
		server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		failed := false
		for server.Flush() == nil {
			msg, err := server.Receive()
			if err != nil {
				return
			}
			if _, ok := msg.(*pgproto3.Sync); ok {
				failed = false
				server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				continue
			}
			if failed {
				continue // as Postgres does until the Sync
			}
			switch msg := msg.(type) {
			case *pgproto3.Query: // a ping, or the start of a transaction
				server.Send(&pgproto3.EmptyQueryResponse{})
				server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			case *pgproto3.Parse:
				if !strings.Contains(msg.Query, "FROM last_reconcile") {
					failed = true
					server.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P01", Message: "no such table"})
					continue
				}
				server.Send(&pgproto3.ParseComplete{})
			case *pgproto3.Describe:
				if msg.ObjectType == 'S' {
					server.Send(&pgproto3.ParameterDescription{ParameterOIDs: []uint32{pgtype.TextOID, pgtype.TimestamptzOID}})
					server.Send(column(pgtype.TextFormatCode))
					continue
				}
				server.Send(column(pgtype.BinaryFormatCode))
			case *pgproto3.Bind:
				server.Send(&pgproto3.BindComplete{})
			case *pgproto3.Execute:
				server.Send(&pgproto3.DataRow{Values: [][]byte{minute}})
				server.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	st, err := store.Open(context.Background(), "postgres://test@"+ln.Addr().String()+"/test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// A repository that is switched on and can't be set up is asked for once, not at
// every settle, and settle itself asks the platform nothing.
func TestSettleAsksOncePerHour(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t) // acme/widgets is on and stored; GitLab doesn't know acme/gadgets
	dashboardRepo(t, env, store.DashboardRepo{Instance: testInstance, Project: "acme/gadgets", CreatedBy: "alice"})
	start := env.Now()
	for _, step := range []struct {
		after time.Duration
		asked bool
	}{{0, true}, {settleInterval, false}, {settleAgain, true}} {
		env.SetNow(start.Add(step.after))
		env.GitLab.Reset()

		env.Engine.settle(env.ctx)

		if n := len(env.GitLab.Requests("", "")); n != 0 {
			t.Errorf("after %v: settle sent GitLab %d requests", step.after, n)
		}
		keys := env.Engine.takeSoonKeys()
		if !step.asked {
			if len(keys) != 0 {
				t.Errorf("after %v: asked for %v, want nothing", step.after, keys)
			}
			continue
		}
		if !slices.Equal(keys, []RepoKey{{testInstance, "acme/gadgets"}}) {
			t.Fatalf("after %v: asked for %v, want acme/gadgets alone:\n%s", step.after, keys, env.Logs())
		}
		if err := env.Engine.ReconcileRepos(env.ctx, keys); err == nil {
			t.Fatal("acme/gadgets was set up, so the test proves nothing")
		}
	}
}

// Another pod marked an instance as being removed, and its signal was lost:
// settle finds it, and the reconcile that it asks for takes the instance's
// projects off the platform and finishes.
func TestARemovalOfAnotherPodFinishes(t *testing.T) {
	t.Parallel()
	for _, projects := range []int{0, 2} {
		t.Run(fmt.Sprintf("%d projects", projects), func(t *testing.T) {
			env := newTestEnv(t)
			if err := env.Store.CreateInstance(env.ctx, store.InstanceRow{Name: "lab", Platform: config.PlatformGitLab, URL: "https://gitlab.lab.example.com"},
				nil, env.Now()); err != nil {
				t.Fatal(err)
			}
			if err := env.Engine.Instances.Load(env.ctx); err != nil {
				t.Fatal(err)
			}
			main, _ := env.Engine.Platforms.Get(testInstance)
			env.Engine.Platforms.Set("lab", main)
			hooks := []string{"/projects/4/hooks/11", "/projects/5/hooks/11"}[:projects]
			for i, hook := range hooks {
				if err := env.Store.UpsertProject(env.ctx, store.Project{Instance: "lab", ProjectID: int64(4 + i),
					Path: []string{"acme/gadgets", "acme/tools"}[i], HookID: 11}); err != nil {
					t.Fatal(err)
				}
				env.GitLab.Reply(http.MethodDelete, hook, http.StatusNoContent, nil)
			}
			if ok, err := env.Store.MarkInstanceRemoving(env.ctx, "lab"); err != nil || !ok {
				t.Fatalf("MarkInstanceRemoving = %v, %v", ok, err)
			}

			env.Engine.settle(env.ctx)

			keys := env.Engine.takeSoonKeys()
			if !slices.Equal(keys, []RepoKey{{Instance: "lab"}}) {
				t.Fatalf("asked for %v, want lab:\n%s", keys, env.Logs())
			}
			if err := env.Engine.ReconcileRepos(env.ctx, keys); err != nil {
				t.Fatalf("ReconcileRepos: %v", err)
			}
			if _, found, err := env.Store.InstanceRow(env.ctx, "lab"); err != nil || found {
				t.Errorf("InstanceRow(lab) = %v, %v; want it gone:\n%s", found, err, env.Logs())
			}
			if _, ok := env.Engine.Instances.Get("lab"); ok {
				t.Error("the registry still has lab")
			}
			for _, hook := range hooks {
				if n := len(env.GitLab.Requests(http.MethodDelete, hook)); n != 1 {
					t.Errorf("%s was deleted %d times, want once", hook, n)
				}
			}
			if n := len(env.GitLab.Requests("", "")); n != projects {
				t.Errorf("GitLab got %d requests, want only the %d deletes", n, projects)
			}
			if _, ok := project(t, env, testProjectID); !ok {
				t.Error("the project of the other instance is gone")
			}
		})
	}
}
