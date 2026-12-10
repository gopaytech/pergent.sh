package dashboard

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// newMembersEnv is a teams env whose sign-in allowlist lets in every
// @example.com address, the domain of every account the env makes.
func newMembersEnv(t *testing.T) *teamsEnv {
	t.Helper()
	return newTeamsEnvWith(t, func(c *config.Config) {
		c.Dashboard.SignIn = config.SignIn{Mode: config.SignInOIDC, AllowedDomains: []string{"example.com"}}
	})
}

// newEmptyAllowlistEnv is a teams env with a sign-in mode set but both
// allowlists empty: no email passes them.
func newEmptyAllowlistEnv(t *testing.T) *teamsEnv {
	t.Helper()
	return newTeamsEnvWith(t, func(c *config.Config) {
		c.Dashboard.SignIn = config.SignIn{Mode: config.SignInOIDC}
	})
}

func memberURL(team, account int64) string {
	return teamURL(team, "/members/"+strconv.FormatInt(account, 10))
}

// memberOf finds the member with username in ms.
func memberOf(ms []TeamMemberView, username string) (TeamMemberView, bool) {
	i := slices.IndexFunc(ms, func(m TeamMemberView) bool { return m.Username == username })
	if i < 0 {
		return TeamMemberView{}, false
	}
	return ms[i], true
}

// storedRoles is the role of each member of team id, by account ID.
func (te *teamsEnv) storedRoles(id int64) map[int64]string {
	te.t.Helper()
	return roleByAccount(te.storedTeam(id).Members)
}

// accountID is the ID of the SSO account of email; the test fails when
// there is none.
func (te *teamsEnv) accountID(email string) int64 {
	te.t.Helper()
	a, found, err := te.st.SSOAccountByEmail(ctx, email)
	if err != nil || !found {
		te.t.Fatalf("SSOAccountByEmail(%s) = %v, %v", email, found, err)
	}
	return a.ID
}

// Who may change a team's members: a viewer of the team and a maintainer of
// another team get 403, anyone else not on the team 404, an unknown team
// 404, and a write without the CSRF token 403. Nothing changes.
func TestTeamMembersAccess(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	viewer := te.accountID("viewer@example.com")
	add := map[string]any{"email": "bob@example.com"}
	role := map[string]any{"role": store.RoleMaintainer}
	before := te.storedRoles(te.payments)

	for name, c := range map[string]*http.Cookie{"viewer": te.viewer, "other maintainer": te.otherMaintainer} {
		wantCode(t, te.sendJSON(c, "POST", teamURL(te.payments, "/members"), add), "POST as "+name, http.StatusForbidden)
		wantCode(t, te.sendJSON(c, "PUT", memberURL(te.payments, viewer), role), "PUT as "+name, http.StatusForbidden)
		wantCode(t, te.send(c, "DELETE", memberURL(te.payments, viewer), ""), "DELETE as "+name, http.StatusForbidden)
	}
	wantCode(t, te.sendJSON(te.other, "POST", teamURL(te.payments, "/members"), add), "POST as other viewer", http.StatusNotFound)
	wantCode(t, te.sendJSON(te.other, "PUT", memberURL(te.payments, viewer), role), "PUT as other viewer", http.StatusNotFound)
	wantCode(t, te.send(te.other, "DELETE", memberURL(te.payments, viewer), ""), "DELETE as other viewer", http.StatusNotFound)

	wantCode(t, te.sendJSON(te.admin, "POST", teamURL(99999, "/members"), add), "POST unknown team", http.StatusNotFound)
	wantCode(t, te.sendJSON(te.admin, "PUT", memberURL(99999, viewer), role), "PUT unknown team", http.StatusNotFound)
	wantCode(t, te.send(te.admin, "DELETE", memberURL(99999, viewer), ""), "DELETE unknown team", http.StatusNotFound)

	for _, w := range []struct{ method, target string }{
		{"POST", teamURL(te.payments, "/members")},
		{"PUT", memberURL(te.payments, viewer)},
		{"DELETE", memberURL(te.payments, viewer)},
	} {
		rec := te.doJSON(w.method, w.target, []*http.Cookie{te.maintainer}, nil, map[string]any{"email": "bob@example.com", "role": store.RoleMaintainer})
		wantCode(t, rec, w.method+" without X-CSRF-Token", http.StatusForbidden)
		wantCSRFCode(t, rec)
	}

	if got := te.storedRoles(te.payments); !maps.Equal(got, before) {
		t.Errorf("members = %v; want %v", got, before)
	}
	if _, found, _ := te.st.SSOAccountByEmail(ctx, "bob@example.com"); found {
		t.Error("an account was made for bob")
	}
	if got := auditDetails(te.env, "team_updated"); len(got) != 0 {
		t.Errorf("team_updated = %q", got)
	}
}

// A maintainer adds an existing SSO account by its email, in any case and
// with spaces around it: a viewer when no role is given. A second add is
// 409. The change is audited with the member's username.
func TestTeamMemberAddExisting(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	bob := te.sso("bob@example.com")
	url := teamURL(te.payments, "/members")

	got := decode[[]TeamMemberView](t, te.sendJSON(te.maintainer, "POST", url, map[string]any{"email": "  Bob@Example.COM "}), "POST bob", http.StatusCreated)
	m, ok := memberOf(got, "bob@example.com")
	if !ok || m.AccountID != bob || m.Role != store.RoleViewer || m.Email != "bob@example.com" || len(got) != 3 {
		t.Errorf("members = %+v", got)
	}
	for _, m := range got {
		if m.Email == "" {
			t.Errorf("member %q has no email", m.Username)
		}
	}
	rec := te.sendJSON(te.maintainer, "POST", url, map[string]any{"email": "bob@example.com", "role": store.RoleMaintainer})
	if rec.Code != http.StatusConflict || errorOf(t, rec) != "this person is on the team already" {
		t.Errorf("second add = %d %s", rec.Code, rec.Body)
	}
	if got := te.storedRoles(te.payments)[bob]; got != store.RoleViewer {
		t.Errorf("bob's role = %q; want viewer", got)
	}
	if got := auditDetails(te.env, "team_updated"); !slices.Equal(got, []string{"Payments: members +bob@example.com:viewer"}) {
		t.Errorf("team_updated = %q", got)
	}
	if got := auditDetails(te.env, "user_added"); len(got) != 0 {
		t.Errorf("user_added = %q", got)
	}
}

// A maintainer invites an email the allowlist lets in: the account is made
// without Added and has not signed in. Both the invite and the team change
// are audited.
func TestTeamMemberInviteByMaintainer(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	got := decode[[]TeamMemberView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/members"),
		map[string]any{"email": "new@example.com", "role": store.RoleMaintainer}), "POST new", http.StatusCreated)
	a, found, err := te.st.SSOAccountByEmail(ctx, "new@example.com")
	if err != nil || !found {
		t.Fatalf("SSOAccountByEmail = %v, %v", found, err)
	}
	if a.Added || a.LastSignInAt != nil {
		t.Errorf("account = added %v, last sign-in %v; want neither", a.Added, a.LastSignInAt)
	}
	if m, ok := memberOf(got, "new@example.com"); !ok || m.AccountID != a.ID || m.Role != store.RoleMaintainer {
		t.Errorf("members = %+v", got)
	}
	if got := auditDetails(te.env, "user_added"); !slices.Equal(got, []string{"new@example.com"}) {
		t.Errorf("user_added = %q", got)
	}
	if got := auditDetails(te.env, "team_updated"); !slices.Equal(got, []string{"Payments: members +new@example.com:maintainer"}) {
		t.Errorf("team_updated = %q", got)
	}
}

// A maintainer may not invite an email the allowlist does not let in, nor
// any email while no sign-in is set up or both allowlists are empty: 403,
// and nothing is written.
func TestTeamMemberInviteRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		te    func(*testing.T) *teamsEnv
		email string
	}{
		"not on the allowlist": {newMembersEnv, "eve@outside.test"},
		"no sign-in mode":      {newTeamsEnv, "new@example.com"},
		"empty allowlists":     {newEmptyAllowlistEnv, "new@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			te := c.te(t)
			before, audited := te.storedRoles(te.payments), len(te.auditEntries())
			rec := te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/members"), map[string]any{"email": c.email})
			if rec.Code != http.StatusForbidden || errorOf(t, rec) != "this email may not sign in: ask an admin" {
				t.Errorf("invite = %d %s", rec.Code, rec.Body)
			}
			if _, found, err := te.st.SSOAccountByEmail(ctx, c.email); err != nil || found {
				t.Errorf("SSOAccountByEmail = %v, %v; want no account", found, err)
			}
			if got := te.auditEntries(); len(got) != audited {
				t.Errorf("audit = %+v; want no new entry", got)
			}
			if got := te.storedRoles(te.payments); !maps.Equal(got, before) {
				t.Errorf("members = %v; want %v", got, before)
			}
		})
	}
}

// An admin invites any email, as POST /api/admin/users does: the account is
// Added, so it signs in whatever the allowlist says.
func TestTeamMemberInviteByAdmin(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	got := decode[[]TeamMemberView](t, te.sendJSON(te.admin, "POST", teamURL(te.payments, "/members"),
		map[string]any{"email": "eve@outside.test"}), "POST eve", http.StatusCreated)
	a, found, err := te.st.SSOAccountByEmail(ctx, "eve@outside.test")
	if err != nil || !found || !a.Added {
		t.Fatalf("account = %+v, %v, %v; want one with Added", a, found, err)
	}
	if m, ok := memberOf(got, "eve@outside.test"); !ok || m.Role != store.RoleViewer {
		t.Errorf("members = %+v", got)
	}
	if got := auditDetails(te.env, "user_added"); !slices.Equal(got, []string{"eve@outside.test"}) {
		t.Errorf("user_added = %q", got)
	}
}

// An admin adds an SSO account that exists: it goes on the team, and its
// Added mark stays false (only Users > Add user sets it on an account that
// exists). A second add is 409, and no user_added is written.
func TestTeamMemberAdminAddsExisting(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	bob := te.sso("bob@example.com")
	url := teamURL(te.payments, "/members")
	got := decode[[]TeamMemberView](t, te.sendJSON(te.admin, "POST", url, map[string]any{"email": "bob@example.com"}), "POST bob", http.StatusCreated)
	if m, ok := memberOf(got, "bob@example.com"); !ok || m.AccountID != bob || m.Role != store.RoleViewer {
		t.Errorf("members = %+v", got)
	}
	a, found, err := te.st.SSOAccountByEmail(ctx, "bob@example.com")
	if err != nil || !found || a.Added {
		t.Errorf("account = %+v, %v, %v; want Added still false", a, found, err)
	}
	rec := te.sendJSON(te.admin, "POST", url, map[string]any{"email": "bob@example.com", "role": store.RoleMaintainer})
	if rec.Code != http.StatusConflict || errorOf(t, rec) != "this person is on the team already" {
		t.Errorf("second add = %d %s", rec.Code, rec.Body)
	}
	if got := te.storedRoles(te.payments)[bob]; got != store.RoleViewer {
		t.Errorf("bob's role = %q; want viewer", got)
	}
	if got := auditDetails(te.env, "user_added"); len(got) != 0 {
		t.Errorf("user_added = %q", got)
	}
}

// An admin invites an email the allowlist lets in and that has no account:
// the account is made with Added set, as for any admin invite.
func TestTeamMemberAdminInvitesAllowlisted(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	got := decode[[]TeamMemberView](t, te.sendJSON(te.admin, "POST", teamURL(te.payments, "/members"),
		map[string]any{"email": "new@example.com"}), "POST new", http.StatusCreated)
	a, found, err := te.st.SSOAccountByEmail(ctx, "new@example.com")
	if err != nil || !found || !a.Added || a.LastSignInAt != nil {
		t.Fatalf("account = %+v, %v, %v; want one with Added, never signed in", a, found, err)
	}
	if m, ok := memberOf(got, "new@example.com"); !ok || m.AccountID != a.ID || m.Role != store.RoleViewer {
		t.Errorf("members = %+v", got)
	}
	if got := auditDetails(te.env, "user_added"); !slices.Equal(got, []string{"new@example.com"}) {
		t.Errorf("user_added = %q", got)
	}
}

// A body that is not an address, a role that is not one, or a field that is
// not known is 400, and nothing is written. On PUT the role is required: no
// role or an empty one is 400, for an admin too, and demotes no one.
func TestTeamMemberBadBody(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	url, audited := teamURL(te.payments, "/members"), len(te.auditEntries())
	before := te.storedRoles(te.payments)
	for _, c := range []struct {
		name string
		body any
		want string
	}{
		{"not an email", map[string]any{"email": "x"}, "that is not an email address"},
		{"bad role", map[string]any{"email": "new@example.com", "role": "owner"}, msgBadMemberRole},
		{"unknown field", map[string]any{"email": "new@example.com", "admin": true}, ""},
	} {
		rec := te.sendJSON(te.maintainer, "POST", url, c.body)
		if rec.Code != http.StatusBadRequest || (c.want != "" && errorOf(t, rec) != c.want) {
			t.Errorf("%s = %d %s; want 400 %q", c.name, rec.Code, rec.Body, c.want)
		}
	}
	me := te.accountID("maintainer@example.com")
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
		body   any
	}{
		{"bad role", te.maintainer, map[string]any{"role": "owner"}},
		{"no role", te.admin, map[string]any{}},
		{"empty role", te.admin, map[string]any{"role": ""}},
	} {
		rec := te.sendJSON(c.cookie, "PUT", memberURL(te.payments, me), c.body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec) != msgBadMemberRole {
			t.Errorf("PUT %s = %d %s", c.name, rec.Code, rec.Body)
		}
	}
	if got := te.storedRoles(te.payments); !maps.Equal(got, before) {
		t.Errorf("members = %v; want %v", got, before)
	}
	if _, found, _ := te.st.SSOAccountByEmail(ctx, "new@example.com"); found {
		t.Error("an account was made")
	}
	if got := te.auditEntries(); len(got) != audited {
		t.Errorf("audit = %+v; want no new entry", got)
	}
}

// A maintainer makes the viewer a maintainer; an account not on the team is
// 404.
func TestTeamMemberRole(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	viewer := te.accountID("viewer@example.com")
	got := decode[[]TeamMemberView](t, te.sendJSON(te.maintainer, "PUT", memberURL(te.payments, viewer),
		map[string]any{"role": store.RoleMaintainer}), "PUT viewer", http.StatusOK)
	if m, ok := memberOf(got, "viewer@example.com"); !ok || m.Role != store.RoleMaintainer || m.Email == "" {
		t.Errorf("members = %+v", got)
	}
	if got := te.storedRoles(te.payments)[viewer]; got != store.RoleMaintainer {
		t.Errorf("stored role = %q", got)
	}
	if got := auditDetails(te.env, "team_updated"); !slices.Equal(got, []string{"Payments: members viewer@example.com:viewer->maintainer"}) {
		t.Errorf("team_updated = %q", got)
	}
	other := te.accountID("other@example.com")
	wantCode(t, te.sendJSON(te.maintainer, "PUT", memberURL(te.payments, other), map[string]any{"role": store.RoleViewer}), "PUT not a member", http.StatusNotFound)
	wantCode(t, te.sendJSON(te.maintainer, "PUT", teamURL(te.payments, "/members/x"), map[string]any{"role": store.RoleViewer}), "PUT bad ID", http.StatusNotFound)
}

// A maintainer removes the viewer; an account not on the team is 404.
func TestTeamMemberRemove(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	viewer := te.accountID("viewer@example.com")
	got := decode[[]TeamMemberView](t, te.send(te.maintainer, "DELETE", memberURL(te.payments, viewer), ""), "DELETE viewer", http.StatusOK)
	if _, ok := memberOf(got, "viewer@example.com"); ok || len(got) != 1 {
		t.Errorf("members = %+v", got)
	}
	if _, still := te.storedRoles(te.payments)[viewer]; still {
		t.Error("the viewer is still stored as a member")
	}
	if got := auditDetails(te.env, "team_updated"); !slices.Equal(got, []string{"Payments: members -viewer@example.com"}) {
		t.Errorf("team_updated = %q", got)
	}
	other := te.accountID("other@example.com")
	wantCode(t, te.send(te.maintainer, "DELETE", memberURL(te.payments, other), ""), "DELETE not a member", http.StatusNotFound)
	wantCode(t, te.send(te.maintainer, "DELETE", memberURL(te.payments, viewer), ""), "DELETE again", http.StatusNotFound)
}

// The sole maintainer can't demote or remove themself (409, nothing
// changes); an admin may do both.
func TestTeamLastMaintainer(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	me := te.accountID("maintainer@example.com")
	before := te.storedRoles(te.payments)

	rec := te.sendJSON(te.maintainer, "PUT", memberURL(te.payments, me), map[string]any{"role": store.RoleViewer})
	if rec.Code != http.StatusConflict || errorOf(t, rec) != "the team needs a maintainer" {
		t.Errorf("self demote = %d %s", rec.Code, rec.Body)
	}
	rec = te.send(te.maintainer, "DELETE", memberURL(te.payments, me), "")
	if rec.Code != http.StatusConflict || errorOf(t, rec) != "the team needs a maintainer" {
		t.Errorf("self remove = %d %s", rec.Code, rec.Body)
	}
	if got := te.storedRoles(te.payments); !maps.Equal(got, before) {
		t.Errorf("members = %v; want %v", got, before)
	}
	if got := auditDetails(te.env, "team_updated"); len(got) != 0 {
		t.Errorf("team_updated = %q", got)
	}

	decode[[]TeamMemberView](t, te.sendJSON(te.admin, "PUT", memberURL(te.payments, me), map[string]any{"role": store.RoleViewer}), "admin demotes", http.StatusOK)
	decode[[]TeamMemberView](t, te.send(te.admin, "DELETE", memberURL(te.payments, me), ""), "admin removes", http.StatusOK)
	if _, still := te.storedRoles(te.payments)[me]; still {
		t.Error("the maintainer is still a member")
	}
}

// With a second maintainer, a maintainer may leave the team, and loses it
// at their next request: 404 for the team while they are on another team,
// and the waiting 403 when they are on no team any more.
func TestTeamMaintainerLeaves(t *testing.T) {
	t.Parallel()
	for name, onWidgets := range map[string]bool{"on another team": true, "on no team": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			te := newMembersEnv(t)
			te.sso("second@example.com")
			decode[[]TeamMemberView](t, te.sendJSON(te.maintainer, "POST", teamURL(te.payments, "/members"),
				map[string]any{"email": "second@example.com", "role": store.RoleMaintainer}), "POST second", http.StatusCreated)
			if onWidgets {
				decode[[]TeamMemberView](t, te.sendJSON(te.admin, "POST", teamURL(te.widgets, "/members"),
					map[string]any{"email": "maintainer@example.com"}), "POST on Widgets", http.StatusCreated)
			}
			me := te.accountID("maintainer@example.com")
			got := decode[[]TeamMemberView](t, te.send(te.maintainer, "DELETE", memberURL(te.payments, me), ""), "leave", http.StatusOK)
			if _, ok := memberOf(got, "maintainer@example.com"); ok {
				t.Errorf("members = %+v", got)
			}
			rec := te.get(te.maintainer, teamURL(te.payments, ""))
			if onWidgets {
				wantCode(t, rec, "GET after leaving", http.StatusNotFound)
			} else {
				wantWaiting(t, rec, "GET after leaving")
			}
		})
	}
}

// A maintainer demoted after teamFor read their role, but before the change
// is made, gets 403 and changes nothing: changeMembers checks the role
// again on the stored team, under its row lock. The test calls
// changeMembers directly with the viewer's session: it stands for a
// maintainer whom another request demoted after teamFor read the role.
func TestTeamMemberAuthorityUnderLock(t *testing.T) {
	t.Parallel()
	te := newMembersEnv(t)
	viewer := te.accountID("viewer@example.com")
	before := te.storedRoles(te.payments)
	applied := false
	_, err := te.d.changeMembers(ctx, Session{AccountID: viewer, Kind: store.AccountSSO, Username: "viewer@example.com"}, te.payments,
		func(tm *store.Team) error {
			applied = true
			tm.Members = nil
			return nil
		})
	if !errors.Is(err, errNotMaintainer) || applied {
		t.Fatalf("changeMembers = %v, applied %v; want errNotMaintainer, not applied", err, applied)
	}
	rec := httptest.NewRecorder()
	te.d.membersAnswer(rec, httptest.NewRequest("PUT", "/", nil), http.StatusOK, te.payments, store.Team{}, err)
	if rec.Code != http.StatusForbidden || errorOf(t, rec) != msgTeamWrite {
		t.Errorf("answer = %d %s; want 403 %q", rec.Code, rec.Body, msgTeamWrite)
	}
	if got := te.storedRoles(te.payments); !maps.Equal(got, before) {
		t.Errorf("members = %v; want %v", got, before)
	}
	if got := auditDetails(te.env, "team_updated"); len(got) != 0 {
		t.Errorf("team_updated = %q", got)
	}
}
