package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func mustPassword(t *testing.T, s *Store, username string) Account {
	t.Helper()
	a, err := s.CreatePasswordAccount(ctx, username, "hash-"+username, false, t0)
	if err != nil {
		t.Fatalf("CreatePasswordAccount(%s): %v", username, err)
	}
	return a
}

func mustPlatform(t *testing.T, s *Store, instance string, userID int64, username string) Account {
	t.Helper()
	a, err := s.UpsertPlatformAccount(ctx, "gitlab", instance, userID, username, t0)
	if err != nil {
		t.Fatalf("UpsertPlatformAccount(%s): %v", username, err)
	}
	return a
}

func mustSSO(t *testing.T, s *Store, email string) Account {
	t.Helper()
	a, err := s.SignInSSOAccount(ctx, email, t0)
	if err != nil {
		t.Fatalf("SignInSSOAccount(%s): %v", email, err)
	}
	return a
}

// addPlatformMember puts a platform account on a team the way the previous
// release did; UpdateTeam refuses platform accounts.
func addPlatformMember(t *testing.T, s *Store, teamID, accountID int64) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `INSERT INTO team_members (team_id, account_id) VALUES ($1, $2)`, teamID, accountID); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordAccountCaseInsensitive(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, err := s.CreatePasswordAccount(ctx, "Admin", "argon-hash", true, t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == 0 || a.Kind != AccountPassword || a.Username != "Admin" || a.PasswordHash != "argon-hash" ||
		!a.MustChangePassword || !a.CreatedAt.Equal(t0) || a.LastSignInAt != nil || a.LockedUntil != nil {
		t.Fatalf("account = %+v", a)
	}
	if _, err := s.CreatePasswordAccount(ctx, "admin", "other", false, t0); !errors.Is(err, ErrExists) {
		t.Fatalf("second CreatePasswordAccount = %v; want ErrExists", err)
	}
	got, found, err := s.PasswordAccount(ctx, "ADMIN")
	if err != nil || !found || got.ID != a.ID || got.Username != "Admin" {
		t.Fatalf("PasswordAccount(ADMIN) = %+v, %v, %v", got, found, err)
	}
	if _, found, err := s.PasswordAccount(ctx, "nobody"); found || err != nil {
		t.Fatalf("PasswordAccount(nobody) = %v, %v", found, err)
	}
	// A platform account of the same name is not a password account.
	mustPlatform(t, s, "main", 5, "carol")
	if _, found, _ := s.PasswordAccount(ctx, "carol"); found {
		t.Fatal("PasswordAccount found a platform account")
	}
	if n, err := s.CountPasswordAccounts(ctx); err != nil || n != 1 {
		t.Fatalf("CountPasswordAccounts = %d, %v; want 1", n, err)
	}
}

func TestPasswordAccountNeedsHash(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	_, err := s.CreatePasswordAccount(ctx, "admin", "", false, t0)
	if err == nil || errors.Is(err, ErrExists) {
		t.Fatalf("CreatePasswordAccount with an empty hash = %v; want an error other than ErrExists", err)
	}
	if n, _ := s.CountPasswordAccounts(ctx); n != 0 {
		t.Fatalf("accounts = %d; want 0", n)
	}
}

func TestDeleteLastPasswordAccount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	first := mustPassword(t, s, "admin")
	if ok, err := s.DeleteAccount(ctx, first.ID); !errors.Is(err, ErrLastPasswordAccount) || ok {
		t.Fatalf("DeleteAccount of the last = %v, %v; want ErrLastPasswordAccount", ok, err)
	}
	if _, found, _ := s.Account(ctx, first.ID); !found {
		t.Fatal("the last password account was deleted")
	}
	second := mustPassword(t, s, "ops")
	if ok, err := s.DeleteAccount(ctx, first.ID); err != nil || !ok {
		t.Fatalf("DeleteAccount with two = %v, %v", ok, err)
	}
	if ok, err := s.DeleteAccount(ctx, first.ID); err != nil || ok {
		t.Fatalf("DeleteAccount again = %v, %v; want false", ok, err)
	}
	if ok, err := s.DeleteAccount(ctx, second.ID); !errors.Is(err, ErrLastPasswordAccount) || ok {
		t.Fatalf("DeleteAccount of the new last = %v, %v", ok, err)
	}
	// A platform account is deleted whatever the password count.
	p := mustPlatform(t, s, "main", 5, "carol")
	if ok, err := s.DeleteAccount(ctx, p.ID); err != nil || !ok {
		t.Fatalf("DeleteAccount of a platform account = %v, %v", ok, err)
	}
}

func TestRecordFailedSignInLocks(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	now := t0.Add(time.Hour)
	for i := 1; i <= 4; i++ {
		locked, err := s.RecordFailedSignIn(ctx, a.ID, now, 5, 15*time.Minute)
		if err != nil || locked {
			t.Fatalf("failure %d: locked %v, %v", i, locked, err)
		}
	}
	got, _, _ := s.Account(ctx, a.ID)
	if got.FailedAttempts != 4 || got.LockedUntil != nil {
		t.Fatalf("after 4 failures = %+v", got)
	}
	locked, err := s.RecordFailedSignIn(ctx, a.ID, now, 5, 15*time.Minute)
	if err != nil || !locked {
		t.Fatalf("5th failure: locked %v, %v", locked, err)
	}
	got, _, _ = s.Account(ctx, a.ID)
	if got.FailedAttempts != 5 || got.LockedUntil == nil || !got.LockedUntil.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("after 5 failures = %+v", got)
	}
	// A failure during the lock does not push it out, and didn't set it.
	if setLock, err := s.RecordFailedSignIn(ctx, a.ID, now.Add(time.Minute), 5, 15*time.Minute); err != nil || setLock {
		t.Fatalf("failure while locked: set the lock %v, %v", setLock, err)
	}
	if got, _, _ = s.Account(ctx, a.ID); !got.LockedUntil.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("lock moved to %v", got.LockedUntil)
	}

	if err := s.RecordSignIn(ctx, a.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Account(ctx, a.ID)
	if got.FailedAttempts != 0 || got.LockedUntil != nil || got.LastSignInAt == nil || !got.LastSignInAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("after RecordSignIn = %+v", got)
	}
}

// Failures from before a lock that has ended don't count towards the next.
func TestRecordFailedSignInRestartsAfterLock(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	for i := 0; i < 5; i++ {
		s.RecordFailedSignIn(ctx, a.ID, t0, 5, time.Minute) //nolint:errcheck // checked by the next call
	}
	locked, err := s.RecordFailedSignIn(ctx, a.ID, t0.Add(2*time.Minute), 5, time.Minute)
	if err != nil || locked {
		t.Fatalf("first failure after the lock ended: locked %v, %v", locked, err)
	}
	if got, _, _ := s.Account(ctx, a.ID); got.FailedAttempts != 1 || got.LockedUntil != nil {
		t.Fatalf("account = %+v; want 1 failure and no lock", got)
	}
}

// Of failures that land at once past the limit, exactly one reports that
// it set the lock, so the lock is recorded once.
func TestRecordFailedSignInSetsLockOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	for i := 0; i < 4; i++ {
		if _, err := s.RecordFailedSignIn(ctx, a.ID, t0, 5, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		sets int
	)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			setLock, err := s.RecordFailedSignIn(ctx, a.ID, t0, 5, time.Hour)
			if err != nil {
				t.Error(err)
			}
			if setLock {
				mu.Lock()
				sets++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if sets != 1 {
		t.Errorf("%d concurrent failures said they set the lock, want 1", sets)
	}
	if got, _, _ := s.Account(ctx, a.ID); got.FailedAttempts != 12 || got.LockedUntil == nil {
		t.Errorf("account = %+v; want 12 failures and a lock", got)
	}
}

func TestSetPasswordClearsFailures(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	for i := 0; i < 5; i++ {
		s.RecordFailedSignIn(ctx, a.ID, t0, 5, time.Hour) //nolint:errcheck // checked below
	}
	if err := s.SetPassword(ctx, a.ID, "new-hash", true); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Account(ctx, a.ID)
	if got.PasswordHash != "new-hash" || !got.MustChangePassword || got.FailedAttempts != 0 || got.LockedUntil != nil {
		t.Fatalf("account = %+v", got)
	}
	p := mustPlatform(t, s, "main", 5, "carol")
	if err := s.SetPassword(ctx, p.ID, "x", false); err == nil {
		t.Error("SetPassword on a platform account = nil error")
	}
}

func TestUpsertPlatformAccount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, err := s.UpsertPlatformAccount(ctx, "gitlab", "main", 42, "alice", t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.Kind != AccountPlatform || a.Platform != "gitlab" || a.Instance != "main" || a.PlatformUserID != 42 ||
		a.Username != "alice" || a.PasswordHash != "" || a.LastSignInAt == nil || !a.LastSignInAt.Equal(t0) || !a.CreatedAt.Equal(t0) {
		t.Fatalf("account = %+v", a)
	}
	later := t0.Add(time.Hour)
	b, err := s.UpsertPlatformAccount(ctx, "gitlab", "main", 42, "alice-renamed", later)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != a.ID || b.Username != "alice-renamed" || !b.LastSignInAt.Equal(later) || !b.CreatedAt.Equal(t0) {
		t.Fatalf("second upsert = %+v; want the same row renamed", b)
	}
	// Accounts hides platform rows by design: count the rows themselves.
	var rows int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE kind = 'platform'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("platform rows = %d, %v; want 1", rows, err)
	}
	if got, err := s.Accounts(ctx); err != nil || len(got) != 0 {
		t.Fatalf("Accounts = %d rows, %v; want none (platform accounts are hidden)", len(got), err)
	}
	// The same user ID on another instance is another account.
	c, err := s.UpsertPlatformAccount(ctx, "gitlab", "other", 42, "alice", t0)
	if err != nil || c.ID == a.ID {
		t.Fatalf("other instance: %+v, %v", c, err)
	}
}

// Platform accounts are not listed, on a team or not; the rest come by
// username ignoring case.
func TestAccountsHidePlatformRows(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	admin := mustPassword(t, s, "admin")
	member := mustPlatform(t, s, "main", 1, "alice")
	mustPlatform(t, s, "main", 2, "aaron")
	zed := mustSSO(t, s, "zed@example.com")
	bea := mustSSO(t, s, "Bea@example.com")
	team, err := s.CreateTeam(ctx, "devs", t0)
	if err != nil {
		t.Fatal(err)
	}
	addPlatformMember(t, s, team.ID, member.ID)

	all, err := s.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, a := range all {
		ids = append(ids, a.ID)
	}
	want := []int64{admin.ID, bea.ID, zed.ID}
	if !slices.Equal(ids, want) {
		t.Fatalf("Accounts = %v; want %v (no platform account)", ids, want)
	}
	// Account still finds a platform row by ID, so a code path that has an
	// ID is not surprised.
	if _, found, err := s.Account(ctx, member.ID); err != nil || !found {
		t.Fatalf("Account(platform) = %v, %v", found, err)
	}
	// The team lists no platform member.
	if got, _, _ := s.Team(ctx, team.ID); len(got.Members) != 0 {
		t.Fatalf("team members = %+v; want none", got.Members)
	}
}

// Waiting accounts are the SSO accounts with role user that signed in and are
// on no team. A local admin, an SSO admin, an invited account that never
// signed in and an old platform account never wait.
func TestCountWaitingAccounts(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	mustPassword(t, s, "root")
	if n, err := s.CountWaitingAccounts(ctx); err != nil || n != 0 {
		t.Fatalf("CountWaitingAccounts with only a local admin = %d, %v; want 0", n, err)
	}
	alice := mustSSO(t, s, "alice@example.com")
	mustSSO(t, s, "zed@example.com")
	boss := mustSSO(t, s, "boss@example.com")
	if err := s.SetAccountRole(ctx, boss.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSSOAccount(ctx, "invited@example.com", t0); err != nil {
		t.Fatal(err)
	}
	mustPlatform(t, s, "main", 1, "old")
	if n, err := s.CountWaitingAccounts(ctx); err != nil || n != 2 {
		t.Fatalf("CountWaitingAccounts = %d, %v; want 2 (alice and zed)", n, err)
	}

	team, err := s.CreateTeam(ctx, "devs", t0)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.UpdateTeam(ctx, team.ID, func(tm *Team) error {
		tm.Members = []TeamMember{{AccountID: alice.ID, Role: RoleViewer}}
		return nil
	}); err != nil || !ok {
		t.Fatalf("UpdateTeam = %v, %v", ok, err)
	}
	if n, err := s.CountWaitingAccounts(ctx); err != nil || n != 1 {
		t.Fatalf("CountWaitingAccounts with alice on a team = %d, %v; want 1", n, err)
	}

	// The invitation signs in: it waits now. An admin made a user waits too.
	mustSSO(t, s, "invited@example.com")
	if err := s.SetAccountRole(ctx, boss.ID, RoleUser); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountWaitingAccounts(ctx); err != nil || n != 3 {
		t.Fatalf("CountWaitingAccounts after the invitation signed in = %d, %v; want 3 (zed, invited, boss)", n, err)
	}
}

func TestDeleteAccountCascades(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	mustPassword(t, s, "admin")
	a := mustSSO(t, s, "alice@example.com")
	se := newSession(t, s, 1, t0)
	se.AccountID = a.ID
	if err := s.CreateSession(ctx, se); err != nil {
		t.Fatal(err)
	}
	team, _ := s.CreateTeam(ctx, "devs", t0)
	if _, err := s.UpdateTeam(ctx, team.ID, func(tm *Team) error { tm.Members = viewers(a.ID); return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteAccount(ctx, a.ID); err != nil || !ok {
		t.Fatalf("DeleteAccount = %v, %v", ok, err)
	}
	if _, found, _ := s.Session(ctx, se.IDHash); found {
		t.Error("the account's session is still there")
	}
	got, _, _ := s.Team(ctx, team.ID)
	if len(got.Members) != 0 {
		t.Errorf("members after the delete = %v", got.Members)
	}
}

func TestDeleteAccountSessions(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPlatform(t, s, "main", 1, "alice")
	b := mustPlatform(t, s, "main", 2, "bob")
	var all []Session
	for i, acct := range []int64{a.ID, a.ID, b.ID} {
		se := newSession(t, s, byte(i+1), t0)
		se.AccountID = acct
		if err := s.CreateSession(ctx, se); err != nil {
			t.Fatal(err)
		}
		all = append(all, se)
	}
	keep := all[0].IDHash
	if err := s.DeleteAccountSessions(ctx, a.ID, keep); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false, true} {
		if _, found, _ := s.Session(ctx, all[i].IDHash); found != want {
			t.Errorf("session %d found = %v; want %v", i, found, want)
		}
	}
	if err := s.DeleteAccountSessions(ctx, a.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.Session(ctx, keep); found {
		t.Error("nil keep left a session")
	}
	if _, found, _ := s.Session(ctx, all[2].IDHash); !found {
		t.Error("another account's session was deleted")
	}
}

// A good password sign-in is recorded only while the account isn't locked.
func TestRecordSignInUnlessLocked(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	for i := 0; i < 5; i++ {
		s.RecordFailedSignIn(ctx, a.ID, t0, 5, 15*time.Minute) //nolint:errcheck // checked below
	}
	if ok, err := s.RecordSignInUnlessLocked(ctx, a.ID, t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("sign-in while locked = %v, %v; want false", ok, err)
	}
	got, _, _ := s.Account(ctx, a.ID)
	if got.LockedUntil == nil || got.FailedAttempts != 5 || got.LastSignInAt != nil {
		t.Fatalf("after a refused sign-in = %+v; want the lock kept", got)
	}
	if ok, err := s.RecordSignInUnlessLocked(ctx, a.ID, t0.Add(15*time.Minute)); err != nil || !ok {
		t.Fatalf("sign-in when the lock ended = %v, %v; want true", ok, err)
	}
	got, _, _ = s.Account(ctx, a.ID)
	if got.LockedUntil != nil || got.FailedAttempts != 0 || got.LastSignInAt == nil {
		t.Fatalf("after a sign-in = %+v", got)
	}
	p := mustPlatform(t, s, "main", 5, "carol")
	if ok, err := s.RecordSignInUnlessLocked(ctx, p.ID, t0); err != nil || ok {
		t.Errorf("a platform account's password sign-in = %v, %v; want false", ok, err)
	}
}

// A password change is made only while the account isn't locked, and clears
// the change asked for.
func TestChangePasswordUnlessLocked(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, err := s.CreatePasswordAccount(ctx, "admin", "old-hash", true, t0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		s.RecordFailedSignIn(ctx, a.ID, t0, 5, 15*time.Minute) //nolint:errcheck // checked below
	}
	if ok, err := s.ChangePasswordUnlessLocked(ctx, a.ID, "new-hash", t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("change while locked = %v, %v; want false", ok, err)
	}
	if got, _, _ := s.Account(ctx, a.ID); got.PasswordHash != "old-hash" || got.LockedUntil == nil {
		t.Fatalf("after a refused change = %+v", got)
	}
	if ok, err := s.ChangePasswordUnlessLocked(ctx, a.ID, "new-hash", t0.Add(15*time.Minute)); err != nil || !ok {
		t.Fatalf("change when the lock ended = %v, %v; want true", ok, err)
	}
	got, _, _ := s.Account(ctx, a.ID)
	if got.PasswordHash != "new-hash" || got.MustChangePassword || got.LockedUntil != nil || got.FailedAttempts != 0 {
		t.Fatalf("after a change = %+v", got)
	}
	if ok, err := s.ChangePasswordUnlessLocked(ctx, a.ID, "", t0.Add(time.Hour)); err == nil || ok {
		t.Errorf("an empty hash = %v, %v; want an error", ok, err)
	}
}

// ResetPassword sets the password, ends the sessions and records the audit
// entry together, or does none of it.
func TestResetPasswordTogether(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustPassword(t, s, "admin")
	if err := s.CreateSession(ctx, Session{IDHash: []byte("h1"), AccountID: a.ID, Username: "admin", CSRF: "c",
		LastSeenAt: t0, CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		s.RecordFailedSignIn(ctx, a.ID, t0, 5, time.Hour) //nolint:errcheck // checked below
	}
	// An audit entry that can't be stored (a NUL byte) undoes the rest.
	bad := AuditEntry{At: t0, Actor: "cli", Action: "password_reset", Detail: "bad\x00"}
	if err := s.ResetPassword(ctx, a.ID, "reset-hash", bad); err == nil {
		t.Fatal("ResetPassword with a bad audit entry = nil error")
	}
	if got, _, _ := s.Account(ctx, a.ID); got.PasswordHash != "hash-admin" {
		t.Fatalf("after a failed reset the hash = %q, want the old one", got.PasswordHash)
	}
	if _, found, _ := s.Session(ctx, []byte("h1")); !found {
		t.Fatal("a failed reset ended the session")
	}

	if err := s.ResetPassword(ctx, a.ID, "reset-hash", AuditEntry{At: t0, Actor: "cli", Action: "password_reset", Detail: "admin"}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Account(ctx, a.ID)
	if got.PasswordHash != "reset-hash" || !got.MustChangePassword || got.LockedUntil != nil || got.FailedAttempts != 0 {
		t.Fatalf("after a reset = %+v", got)
	}
	if _, found, _ := s.Session(ctx, []byte("h1")); found {
		t.Error("the reset kept the session")
	}
	if log, _ := s.AuditLog(ctx, 0, 10); len(log) != 1 || log[0].Action != "password_reset" {
		t.Errorf("audit = %+v", log)
	}
	p := mustPlatform(t, s, "main", 5, "carol")
	if err := s.ResetPassword(ctx, p.ID, "x", AuditEntry{At: t0, Actor: "cli", Action: "password_reset"}); err == nil {
		t.Error("ResetPassword on a platform account = nil error")
	}
	if log, _ := s.AuditLog(ctx, 0, 10); len(log) != 1 {
		t.Errorf("a refused reset was audited: %+v", log)
	}
}

func TestNormalizeEmail(t *testing.T) {
	good := map[string]string{
		"alice@example.com":      "alice@example.com",
		"Alice@Example.COM":      "alice@example.com",
		"a.b+tag@sub.example.io": "a.b+tag@sub.example.io",
		// ASCII lower-casing only: the Kelvin sign (U+212A) is not a "K", and
		// is kept as it is, so it can't fold into "k".
		"K@example.com": "K@example.com",
		"İ@example.com": "İ@example.com",
	}
	for in, want := range good {
		got, err := NormalizeEmail(in)
		if err != nil || got != want {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if got, _ := NormalizeEmail("K@example.com"); got == "k@example.com" {
		t.Error("the Kelvin sign was folded to k")
	}
	for _, in := range []string{
		"", " ", "alice", "@example.com", "alice@", "a@b@example.com", "alice@@example.com",
		" alice@example.com", "alice@example.com ", "alice@exam ple.com", "ali ce@example.com",
		"alice@example.com\n", "alice@example.com\x00", "\talice@example.com",
		" alice@example.com", "alice@example.com ", "ali‍ce@example.com",
		"Alice <alice@example.com>", "alice@example.com, bob@example.com", "\"a b\"@example.com",
		"alice@example.com;bob@example.com", "alice(comment)@example.com", "ali\xffce@example.com",
	} {
		if got, err := NormalizeEmail(in); !errors.Is(err, ErrBadEmail) {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want ErrBadEmail", in, got, err)
		}
	}
	long := strings.Repeat("a", 250) + "@b.co"
	if _, err := NormalizeEmail(long); !errors.Is(err, ErrBadEmail) {
		t.Error("an email over 254 bytes was accepted")
	}
}

// An invited email, then its first sign-in, is one row.
func TestAddThenSignInSSOAccount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	added, err := s.AddSSOAccount(ctx, "a@example.com", t0)
	if err != nil {
		t.Fatal(err)
	}
	if added.Kind != AccountSSO || added.Email != "a@example.com" || added.Username != "a@example.com" || !added.Added ||
		added.Role != RoleUser || added.LastSignInAt != nil || added.PasswordHash != "" || added.Platform != "" ||
		added.Instance != "" || added.PlatformUserID != 0 || !added.CreatedAt.Equal(t0) {
		t.Fatalf("added = %+v; want an invited user", added)
	}
	later := t0.Add(time.Hour)
	in, err := s.SignInSSOAccount(ctx, "A@Example.com", later)
	if err != nil {
		t.Fatal(err)
	}
	if in.ID != added.ID || !in.Added || in.Role != RoleUser || in.LastSignInAt == nil || !in.LastSignInAt.Equal(later) ||
		!in.CreatedAt.Equal(t0) || in.Email != "a@example.com" {
		t.Fatalf("signed in = %+v; want the same row, Added, signed in at %v", in, later)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE kind = 'sso'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("sso rows = %d, %v; want 1", n, err)
	}
	// Adding again keeps the sign-in time and the role.
	if err := s.SetAccountRole(ctx, added.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	again, err := s.AddSSOAccount(ctx, "a@EXAMPLE.com", later.Add(time.Hour))
	if err != nil || again.ID != added.ID || again.Role != RoleAdmin || again.LastSignInAt == nil || !again.LastSignInAt.Equal(later) {
		t.Fatalf("AddSSOAccount again = %+v, %v; want the same row, still admin, still signed in", again, err)
	}
	got, found, err := s.SSOAccountByEmail(ctx, "A@example.COM")
	if err != nil || !found || got.ID != added.ID {
		t.Fatalf("SSOAccountByEmail = %+v, %v, %v", got, found, err)
	}
	if _, found, err := s.SSOAccountByEmail(ctx, "nobody@example.com"); err != nil || found {
		t.Fatalf("SSOAccountByEmail of nobody = %v, %v", found, err)
	}
	if _, _, err := s.SSOAccountByEmail(ctx, "not an email"); err == nil {
		t.Error("SSOAccountByEmail of a bad email = nil error")
	}
	for _, bad := range []string{"", "a@b@c", " a@example.com"} {
		if _, err := s.AddSSOAccount(ctx, bad, t0); err == nil {
			t.Errorf("AddSSOAccount(%q) = nil error", bad)
		}
		if _, err := s.SignInSSOAccount(ctx, bad, t0); err == nil {
			t.Errorf("SignInSSOAccount(%q) = nil error", bad)
		}
	}
}

func TestSignInSSOAccountNotAdded(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, err := s.SignInSSOAccount(ctx, "new@example.com", t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.Added || a.Role != RoleUser || a.Kind != AccountSSO || a.LastSignInAt == nil || !a.LastSignInAt.Equal(t0) {
		t.Fatalf("account = %+v; want a user that signed in and was not added", a)
	}
	// A second sign-in keeps Added false and the creation time.
	b, err := s.SignInSSOAccount(ctx, "new@example.com", t0.Add(time.Minute))
	if err != nil || b.ID != a.ID || b.Added || !b.CreatedAt.Equal(t0) || !b.LastSignInAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("second sign-in = %+v, %v", b, err)
	}
}

// Two addresses that differ beyond ASCII case are two accounts, and the
// Kelvin sign never takes over the account of a plain "k".
func TestSSOAccountsStayApart(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	plain := mustSSO(t, s, "k@example.com")
	kelvin, err := s.SignInSSOAccount(ctx, "K@example.com", t0)
	switch {
	case errors.Is(err, ErrExists):
		// A database whose lower() folds the Kelvin sign refuses the second
		// address; it is never merged.
	case err != nil:
		t.Fatal(err)
	case kelvin.ID == plain.ID:
		t.Fatalf("the Kelvin sign signed in to the account of k: %+v", kelvin)
	}
	if got, found, err := s.SSOAccountByEmail(ctx, "K@example.com"); err != nil || !found || got.ID != plain.ID {
		t.Fatalf("SSOAccountByEmail(K) = %+v, %v, %v; want the plain account", got, found, err)
	}
}

func TestSetAccountRole(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a := mustSSO(t, s, "a@example.com")
	if err := s.SetAccountRole(ctx, a.ID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Account(ctx, a.ID); got.Role != RoleAdmin {
		t.Fatalf("role = %q; want admin", got.Role)
	}
	if err := s.SetAccountRole(ctx, a.ID, RoleUser); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Account(ctx, a.ID); got.Role != RoleUser {
		t.Fatalf("role = %q; want user", got.Role)
	}
	for _, role := range []string{"", "viewer", "maintainer", "owner"} {
		if err := s.SetAccountRole(ctx, a.ID, role); err == nil {
			t.Errorf("SetAccountRole(%q) = nil error", role)
		}
	}
	if err := s.SetAccountRole(ctx, 9999, RoleAdmin); err == nil {
		t.Error("SetAccountRole of an unknown account = nil error")
	}
	// A password account is an admin and can't be made a user.
	p := mustPassword(t, s, "admin")
	if p.Role != RoleAdmin {
		t.Errorf("password account role = %q; want admin", p.Role)
	}
	if err := s.SetAccountRole(ctx, p.ID, RoleUser); err == nil {
		t.Error("SetAccountRole of a password account = nil error")
	}
}

// The previous release is rolled back onto the migrated database: a
// password account it makes (it knows no role) is still an admin, and an
// SSO account can't sign in with a password.
func TestPasswordAccountsAreAdmins(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO accounts (kind, username, password_hash, created_at)
		VALUES ('password', 'old', 'hash', $1)`, t0); err != nil {
		t.Fatal(err)
	}
	a, found, err := s.PasswordAccount(ctx, "old")
	if err != nil || !found || a.Role != RoleAdmin {
		t.Fatalf("PasswordAccount = %+v, %v, %v; want an admin", a, found, err)
	}
	mustSSO(t, s, "a@example.com")
	if _, found, _ := s.PasswordAccount(ctx, "a@example.com"); found {
		t.Error("PasswordAccount found an SSO account")
	}
	if n, _ := s.CountPasswordAccounts(ctx); n != 1 {
		t.Errorf("CountPasswordAccounts = %d; want 1", n)
	}
	// The row checks keep an SSO account free of a password and a platform
	// identity.
	for _, q := range []string{
		`INSERT INTO accounts (kind, username, email, password_hash, created_at) VALUES ('sso', 'x', 'x@example.com', 'h', now())`,
		`INSERT INTO accounts (kind, username, email, platform, instance, platform_user_id, created_at) VALUES ('sso', 'y', 'y@example.com', 'gitlab', 'main', 1, now())`,
		`INSERT INTO accounts (kind, username, created_at) VALUES ('sso', 'z', now())`,
		`INSERT INTO accounts (kind, username, email, password_hash, created_at) VALUES ('password', 'w', 'w@example.com', 'h', now())`,
		`INSERT INTO accounts (kind, username, created_at) VALUES ('other', 'v', now())`,
	} {
		if _, err := s.pool.Exec(ctx, q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
}

// [CI] Two first sign-ins of one address that run at the same time both
// succeed and share one row: the loser of the race on lower(email) runs its
// statement again.
func TestSSOFirstSignInsRace(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	const n = 8
	var wg sync.WaitGroup
	ids := make([]int64, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var a Account
			if i%2 == 0 {
				a, errs[i] = s.SignInSSOAccount(ctx, "Racer@Example.com", t0)
			} else {
				a, errs[i] = s.AddSSOAccount(ctx, "racer@example.com", t0)
			}
			ids[i] = a.ID
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil || ids[i] == 0 || ids[i] != ids[0] {
			t.Fatalf("racer %d: id %d, %v; want one shared row and no error", i, ids[i], errs[i])
		}
	}
	var rows int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE kind = 'sso'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("sso rows = %d, %v; want 1", rows, err)
	}
}

// [CI] A maintainer's invite makes a plain SSO user that is not Added and
// has never signed in, and says it made it. An invite of an email that has
// an account already returns that row unchanged (an admin's Added stays)
// and says it made nothing. An email that is not an address is an error.
func TestInviteSSOAccount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	a, made, err := s.InviteSSOAccount(ctx, "Carol@Example.com", t0)
	if err != nil {
		t.Fatal(err)
	}
	if !made || a.Kind != AccountSSO || a.Email != "carol@example.com" || a.Added || a.LastSignInAt != nil || a.Role != RoleUser {
		t.Fatalf("invited = %+v, made %v; want a plain SSO user, not Added, never signed in, made", a, made)
	}
	again, made, err := s.InviteSSOAccount(ctx, "carol@example.com", t0.Add(time.Hour))
	if err != nil || made || again.ID != a.ID || again.Added {
		t.Fatalf("invite again = %+v, made %v, %v; want the same row, Added false, not made", again, made, err)
	}
	// An admin's invitation keeps its Added flag.
	adm, err := s.AddSSOAccount(ctx, "dave@example.com", t0)
	if err != nil {
		t.Fatal(err)
	}
	kept, made, err := s.InviteSSOAccount(ctx, "dave@example.com", t0.Add(time.Hour))
	if err != nil || made || kept.ID != adm.ID || !kept.Added {
		t.Fatalf("invite of an added email = %+v, made %v, %v; want the same row, Added true, not made", kept, made, err)
	}
	// An account made by a sign-in is not made again either.
	signed, err := s.SignInSSOAccount(ctx, "erin@example.com", t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, made, err := s.InviteSSOAccount(ctx, "erin@example.com", t0.Add(time.Hour)); err != nil || made || got.ID != signed.ID {
		t.Fatalf("invite of a signed-in email = %+v, made %v, %v; want the same row, not made", got, made, err)
	}
	if _, _, err := s.InviteSSOAccount(ctx, "not-an-email", t0); err == nil {
		t.Fatal("InviteSSOAccount(not-an-email) = nil; want an error")
	}
}

// Only data that Postgres refuses gives a code. Any other error can go away
// when the same data is sent again.
func TestRefusedDataCode(t *testing.T) {
	t.Parallel()
	pg := func(code string) error {
		return fmt.Errorf("finish: %w", &pgconn.PgError{Severity: "ERROR", Code: code, Message: "text of the data"})
	}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"half of a character in jsonb", pg("22P02"), "22P02"},
		{"a number that is too big", pg("22003"), "22003"},
		{"over a limit", pg("54000"), "54000"},
		{"nested too deep", pg("54001"), "54001"},
		{"unique violation", pg("23505"), ""},
		{"no such table", pg("42P01"), ""},
		{"deadlock", pg("40P01"), ""},
		{"disk full", pg("53100"), ""},
		{"shutdown", pg("57P01"), ""},
		{"no code", pg(""), ""},
		{"not from Postgres", context.DeadlineExceeded, ""},
		{"none", nil, ""},
	} {
		if got := RefusedDataCode(c.err); got != c.want {
			t.Errorf("%s: code = %q; want %q", c.name, got, c.want)
		}
	}
}
