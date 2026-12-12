package store

import (
	"strings"
	"testing"
	"time"
)

func TestAuditLogPaging(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	actor := int64(7)
	for i, action := range []string{"team.create", "team.update", "account.delete"} {
		e := AuditEntry{At: t0.Add(time.Duration(i) * time.Minute), Actor: "admin", Action: action}
		if i == 0 {
			e.ActorID, e.Instance, e.Project, e.Detail = &actor, "main", "acme/widgets", "devs"
		}
		if err := s.Audit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.AuditLog(ctx, 0, 2)
	if err != nil || len(page) != 2 || page[0].Action != "account.delete" || page[1].Action != "team.update" || page[0].ID <= page[1].ID {
		t.Fatalf("AuditLog(0, 2) = %+v, %v; want the newest two", page, err)
	}
	rest, err := s.AuditLog(ctx, page[1].ID, 2)
	if err != nil || len(rest) != 1 || rest[0].Action != "team.create" {
		t.Fatalf("AuditLog(last, 2) = %+v, %v; want the remaining one", rest, err)
	}
	e := rest[0]
	if e.ActorID == nil || *e.ActorID != 7 || e.Actor != "admin" || e.Instance != "main" || e.Project != "acme/widgets" ||
		e.Detail != "devs" || !e.At.Equal(t0) {
		t.Fatalf("entry = %+v", e)
	}
	if page[0].ActorID != nil || page[0].Instance != "" || page[0].Detail != "" {
		t.Fatalf("entry without an actor ID or target = %+v", page[0])
	}
}

func TestSearchAudit(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for i, e := range []AuditEntry{
		{Actor: "alice", Action: "command_refused", Instance: "main", Project: "acme/widgets", Detail: "mr=12 command=dismiss"},
		{Actor: "bob (password)", Action: "user_added", Detail: "carol@example.com"},
		{Actor: "alice", Action: "settings_updated", Instance: "main", Project: "acme/gadgets", Detail: "skills"},
		{Actor: "dave", Action: "team_updated", Detail: "100%_done"},
		{Actor: "alice", Action: "settings_updated", Instance: "main", Project: "acme/widgets", Detail: "approve"},
	} {
		e.At = t0.Add(time.Duration(i) * time.Minute)
		if err := s.Audit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	details := func(text, action string, before int64) []string {
		t.Helper()
		got, err := s.SearchAudit(ctx, before, text, action, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range got {
			out = append(out, e.Action+":"+e.Detail)
		}
		return out
	}
	for _, c := range []struct {
		text, action string
		want         []string
	}{
		{"", "", []string{"settings_updated:approve", "team_updated:100%_done", "settings_updated:skills", "user_added:carol@example.com",
			"command_refused:mr=12 command=dismiss"}},
		{"ALICE", "", []string{"settings_updated:approve", "settings_updated:skills", "command_refused:mr=12 command=dismiss"}},
		{"command refused", "", []string{"command_refused:mr=12 command=dismiss"}},
		{"main/acme/widgets", "", []string{"settings_updated:approve", "command_refused:mr=12 command=dismiss"}},
		{"carol@", "", []string{"user_added:carol@example.com"}},
		{"password", "", []string{"user_added:carol@example.com"}},
		{"%", "", []string{"team_updated:100%_done"}},
		{"_done", "", []string{"team_updated:100%_done"}},
		{"nobody", "", nil},
		// action is an exact match, alone or with the text.
		{"", "settings_updated", []string{"settings_updated:approve", "settings_updated:skills"}},
		{"widgets", "settings_updated", []string{"settings_updated:approve"}},
		{"alice", "user_added", nil},
		{"", "settings", nil},
		{"", "SETTINGS_UPDATED", nil},
		{"", "settings_%", nil},
	} {
		if got := details(c.text, c.action, 0); strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("SearchAudit(%q, %q) = %v, want %v", c.text, c.action, got, c.want)
		}
	}
	// The search pages like the log: older than before, with the action too.
	newest, err := s.SearchAudit(ctx, 0, "alice", "settings_updated", 1)
	if err != nil || len(newest) != 1 || newest[0].Detail != "approve" {
		t.Fatal(newest, err)
	}
	if got := details("alice", "settings_updated", newest[0].ID); strings.Join(got, ",") != "settings_updated:skills" {
		t.Errorf("SearchAudit(alice, settings_updated, before newest) = %v", got)
	}

	// AuditActions lists each action once, sorted.
	actions, err := s.AuditActions(ctx)
	if err != nil || strings.Join(actions, ",") != "command_refused,settings_updated,team_updated,user_added" {
		t.Errorf("AuditActions = %v, %v", actions, err)
	}
}

func TestAuditLogBigintCursor(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	// With no entry, AuditActions is an empty list, not nil.
	if got, err := s.AuditActions(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("AuditActions on an empty log = %#v, %v; want []", got, err)
	}
	if err := s.Audit(ctx, AuditEntry{At: t0, Actor: "admin", Action: "x"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AuditLog(ctx, 3_000_000_000, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("AuditLog(3e9, 10) = %+v, %v; want the entry below the cursor", got, err)
	}
}

func TestAuditEntriesOutliveAccounts(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	mustPassword(t, s, "admin")
	a := mustPlatform(t, s, "main", 1, "alice")
	if err := s.Audit(ctx, AuditEntry{At: t0, ActorID: &a.ID, Actor: "alice", Action: "team.create"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteAccount(ctx, a.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got, err := s.AuditLog(ctx, 0, 10); err != nil || len(got) != 1 {
		t.Fatalf("AuditLog after the account is gone = %+v, %v", got, err)
	}
}

func TestPruneAudit(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	for _, at := range []time.Time{t0, t0.Add(time.Hour), t0.Add(2 * time.Hour)} {
		if err := s.Audit(ctx, AuditEntry{At: at, Actor: "admin", Action: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PruneAudit(ctx, t0.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PruneAudit = %d, %v; want 1", n, err)
	}
	if got, _ := s.AuditLog(ctx, 0, 10); len(got) != 2 {
		t.Fatalf("entries left = %d; want 2", len(got))
	}
}
