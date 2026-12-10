package dashboard

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	msgMemberThere     = "this person is on the team already"
	msgMayNotSignIn    = "this email may not sign in: ask an admin"
	msgNeedsMaintainer = "the team needs a maintainer"
	msgBadMemberAdd    = `the body must be {"email": ..., "role": "viewer" or "maintainer"}`
	msgBadMemberChange = `the body must be {"role": "viewer" or "maintainer"}`
)

// The errors changeMembers and its apply return. The handlers answer them
// as 409, 409, 404 and 403 (membersAnswer).
var (
	errNeedsMaintainer = errors.New(msgNeedsMaintainer)
	errMemberThere     = errors.New(msgMemberThere)
	errNotMember       = errors.New("the account is not on the team")
	// errNotMaintainer is a non-admin who is no longer a maintainer of the
	// team when the change is made: teamFor checked it before the row lock.
	errNotMaintainer = errors.New(msgTeamWrite)
	// errTeamGone is a team removed after teamFor read it: 404 too.
	errTeamGone = errors.New("the team isn't there")
)

// memberRole checks a member's role from a body: "" is viewer. ok is false
// for anything but "", viewer or maintainer.
func memberRole(role string) (string, bool) {
	switch role {
	case "":
		return store.RoleViewer, true
	case store.RoleViewer, store.RoleMaintainer:
		return role, true
	}
	return "", false
}

// accountPathID is the request's {accountId}; ok is false when it isn't
// one, as pathID does for {id}.
func accountPathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("accountId"), 10, 64)
	return id, err == nil && id > 0
}

// changeMembers changes the members of team teamID with apply, in one
// UpdateTeam, so two changes at the same time never undo each other. A
// non-admin must still be a maintainer of the team as it is stored now
// (errNotMaintainer), and may not leave the team with no maintainer
// (errNeedsMaintainer); an admin may do both. When a check or apply fails
// nothing is stored and its error comes back; a team removed meanwhile is
// errTeamGone. A change is audited as team_updated, with the teamChanges
// detail.
func (d *Dashboard) changeMembers(ctx context.Context, se Session, teamID int64, apply func(*store.Team) error) (store.Team, error) {
	var before, after store.Team
	found, err := d.Store.UpdateTeam(ctx, teamID, func(t *store.Team) error {
		// teamFor read the role before the row lock: another request may
		// have demoted or removed the session since.
		if !se.Admin && roleByAccount(t.Members)[se.AccountID] != store.RoleMaintainer {
			return errNotMaintainer
		}
		before = *t
		before.Members, before.Repos = slices.Clone(t.Members), slices.Clone(t.Repos)
		if err := apply(t); err != nil {
			return err
		}
		if !se.Admin && !slices.ContainsFunc(t.Members, func(m store.TeamMember) bool { return m.Role == store.RoleMaintainer }) {
			return errNeedsMaintainer
		}
		after = *t
		after.Members = slices.Clone(t.Members)
		return nil
	})
	if err != nil {
		return store.Team{}, err
	}
	if !found {
		return store.Team{}, errTeamGone
	}
	// One member changes per call: read that account only.
	userName := func(id int64) string {
		if a, found, err := d.Store.Account(ctx, id); err == nil && found {
			return a.Username
		}
		return "#" + strconv.FormatInt(id, 10)
	}
	if parts := teamChanges(before, after, userName); len(parts) > 0 {
		d.Log.Info("dashboard: team changed", "team", after.Name, "changed", strings.Join(parts, ", "), "by", se.Username)
		d.audit(ctx, se, "team_updated", "", "", after.Name+": "+strings.Join(parts, ", "))
	}
	return after, nil
}

// membersAnswer answers a member change of team teamID: the team's members
// as changeMembers left them (t) with status, or the error it returned.
func (d *Dashboard) membersAnswer(w http.ResponseWriter, r *http.Request, status int, teamID int64, t store.Team, err error) {
	switch {
	case errors.Is(err, errNeedsMaintainer):
		writeError(w, http.StatusConflict, msgNeedsMaintainer)
	case errors.Is(err, errMemberThere):
		writeError(w, http.StatusConflict, msgMemberThere)
	case errors.Is(err, errNotMember), errors.Is(err, errTeamGone):
		notFound(w)
	case errors.Is(err, errNotMaintainer):
		writeError(w, http.StatusForbidden, msgTeamWrite)
	case errors.Is(err, store.ErrUnknownAccount):
		// The account was removed since it was read.
		writeError(w, http.StatusBadRequest, msgMembers)
	case err != nil:
		d.Log.Error("dashboard: changing a team's members failed", "team", teamID, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
	default:
		d.writeMembers(w, r, status, t)
	}
}

// writeMembers answers t's members, by account ID, with their emails: only
// the team's maintainers and admins change members, and they see them.
func (d *Dashboard) writeMembers(w http.ResponseWriter, r *http.Request, status int, t store.Team) {
	accounts, err := d.accountsByID(r.Context())
	if err != nil {
		d.failed(w, r, "reading the team", err)
		return
	}
	members := slices.Clone(t.Members)
	slices.SortFunc(members, func(a, b store.TeamMember) int { return cmp.Compare(a.AccountID, b.AccountID) })
	out := make([]TeamMemberView, 0, len(members))
	for _, m := range members {
		a := accounts[m.AccountID]
		out = append(out, TeamMemberView{AccountID: m.AccountID, Username: a.Username, Email: a.Email, Role: m.Role})
	}
	writeJSON(w, status, out)
}

// --- POST /api/teams/{id}/members ---

// addTeamMember puts the person with an email on the team: JSON {"email",
// "role"} (role "" is viewer). An SSO account with that email is added. An
// email with no account is invited: by an admin as POST /api/admin/users
// does (Added set), by a maintainer only when the live sign-in allowlist
// lets the email in already (Added not set), else 403. Every 400 and the 403
// come before anything is written. An invite that makes the account is
// audited as user_added. The route only changes team membership: it never
// sets Added on an account that exists (Users > Add user does that).
func (d *Dashboard) addTeamMember(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	t, _, ok := d.teamFor(w, r, RoleMaintainer)
	if !ok {
		return
	}
	var in struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, msgBadMemberAdd)
		return
	}
	email, err := store.NormalizeEmail(strings.TrimSpace(in.Email))
	if err != nil {
		writeError(w, http.StatusBadRequest, msgBadEmail)
		return
	}
	role, ok := memberRole(in.Role)
	if !ok {
		writeError(w, http.StatusBadRequest, msgBadMemberRole)
		return
	}
	acc, found, err := d.Store.SSOAccountByEmail(ctx, email)
	if err != nil {
		d.failed(w, r, "loading an account", err)
		return
	}
	if !found {
		// made is false when another invite or a sign-in made the account
		// meanwhile: this request did not add it, so it does not audit it.
		// An admin's AddSSOAccount sets Added on the row in any case, so it
		// always counts.
		made := true
		if se.Admin {
			acc, err = d.Store.AddSSOAccount(ctx, email, d.now())
		} else {
			s, serr := d.signInSettings(ctx)
			if serr != nil {
				// Fail closed: without the allowlist, no invite.
				d.failed(w, r, "reading the sign-in settings", serr)
				return
			}
			if !s.mayInvite(email) {
				writeError(w, http.StatusForbidden, msgMayNotSignIn)
				return
			}
			acc, made, err = d.Store.InviteSSOAccount(ctx, email, d.now())
		}
		if errors.Is(err, store.ErrExists) {
			// Another address that reads the same once lower-cased.
			writeError(w, http.StatusConflict, msgUserAdded)
			return
		}
		if err != nil {
			d.Log.Error("dashboard: inviting a team member failed", "team", t.ID, "error", err.Error())
			writeError(w, http.StatusInternalServerError, msgWriteFailed)
			return
		}
		// The account stays when the team change below fails (404, 409):
		// that is harmless, as the email is on the allowlist or was added
		// by an admin.
		if made {
			d.Log.Info("dashboard: user added", "team", t.ID, "by", se.Username)
			d.audit(ctx, se, "user_added", "", "", acc.Username)
		}
	}
	after, err := d.changeMembers(ctx, se, t.ID, func(tm *store.Team) error {
		if slices.ContainsFunc(tm.Members, func(m store.TeamMember) bool { return m.AccountID == acc.ID }) {
			return errMemberThere
		}
		tm.Members = append(tm.Members, store.TeamMember{AccountID: acc.ID, Role: role})
		return nil
	})
	d.membersAnswer(w, r, http.StatusCreated, t.ID, after, err)
}

// --- PUT /api/teams/{id}/members/{accountId} ---

// setTeamMemberRole sets a member's role on the team: JSON {"role"}, which
// must be "viewer" or "maintainer" (no role or "" is 400, so a body sent by
// mistake never demotes anyone). An account not on the team is 404.
func (d *Dashboard) setTeamMemberRole(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	t, _, ok := d.teamFor(w, r, RoleMaintainer)
	if !ok {
		return
	}
	account, ok := accountPathID(r)
	if !ok {
		notFound(w)
		return
	}
	var in struct {
		Role string `json:"role"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, msgBadMemberChange)
		return
	}
	role, ok := memberRole(in.Role)
	if !ok || in.Role == "" {
		writeError(w, http.StatusBadRequest, msgBadMemberRole)
		return
	}
	after, err := d.changeMembers(ctx, se, t.ID, func(tm *store.Team) error {
		on := false
		for i := range tm.Members {
			if tm.Members[i].AccountID == account {
				tm.Members[i].Role, on = role, true
			}
		}
		if !on {
			return errNotMember
		}
		return nil
	})
	d.membersAnswer(w, r, http.StatusOK, t.ID, after, err)
}

// --- DELETE /api/teams/{id}/members/{accountId} ---

// removeTeamMember takes a member off the team; the account stays. An
// account not on the team is 404. A maintainer who removes themself loses
// the team at their next request.
func (d *Dashboard) removeTeamMember(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	t, _, ok := d.teamFor(w, r, RoleMaintainer)
	if !ok {
		return
	}
	account, ok := accountPathID(r)
	if !ok {
		notFound(w)
		return
	}
	after, err := d.changeMembers(ctx, se, t.ID, func(tm *store.Team) error {
		n := len(tm.Members)
		tm.Members = slices.DeleteFunc(tm.Members, func(m store.TeamMember) bool { return m.AccountID == account })
		if len(tm.Members) == n {
			return errNotMember
		}
		return nil
	})
	d.membersAnswer(w, r, http.StatusOK, t.ID, after, err)
}
