package dashboard

import (
	"context"
	"net/http"

	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The security scan model lists of the admin and of a team. A scan uses the
// first list with entries: the repository's, its owner team's, the admin's
// (chain.ScanList), else the repository's model chain. A list saved with no
// entries counts as none.

// auditInherit is the audit detail of a list cleared.
const auditInherit = "inherit"

// scanAudit is the audit detail of a scan list save: who it is for, then the
// names, or "inherit" when it was cleared.
func scanAudit(who string, refs []store.EntryRef, known map[store.EntryRef]instances.Model) string {
	if len(refs) == 0 {
		return "security scan " + who + ": " + auditInherit
	}
	return "security scan " + who + ": " + entryNames(refs, known)
}

// ownScanList is the entries of the list at scope (global, or team teamID),
// found only with entries.
func (d *Dashboard) ownScanList(ctx context.Context, scope string, teamID int64) (store.Chain, bool, error) {
	c, found, err := d.Store.ChainOf(ctx, store.ChainScan, scope, teamID, "", "")
	if err != nil || !found || len(c.Entries) == 0 {
		return store.Chain{}, false, err
	}
	return c, true, nil
}

// globalScanShown is the admin's scan list: its own (source "global"), else
// the global model chain (source "chain").
func (d *Dashboard) globalScanShown(ctx context.Context) (shownChain, error) {
	own, ok, err := d.ownScanList(ctx, store.ScopeGlobal, 0)
	if err != nil {
		return shownChain{}, err
	}
	if !ok {
		c, err := d.globalShown(ctx)
		c.source, c.noFixed = sourceRepositoryChain, true
		return c, err
	}
	in, err := d.chainEntries(ctx)
	if err != nil {
		return shownChain{}, err
	}
	in.Scope, in.Refs, in.SavedByAdmin = store.ScopeGlobal, own.Entries, true
	return shownChain{scope: store.ScopeGlobal, source: store.ScopeGlobal, in: in, noFixed: true}, nil
}

// teamScanShown is team t's scan list: its own (source "team"), else the
// admin's (source "global"), else the team's model chain in effect (source
// "chain").
func (d *Dashboard) teamScanShown(ctx context.Context, t store.Team) (shownChain, error) {
	own, ok, err := d.ownScanList(ctx, store.ScopeTeam, t.ID)
	if err != nil {
		return shownChain{}, err
	}
	if ok {
		in, err := d.chainEntries(ctx)
		if err != nil {
			return shownChain{}, err
		}
		in.Scope, in.Refs, in.OwnerTeam, in.SavedByAdmin = store.ScopeTeam, own.Entries, t.ID, own.SavedByAdmin
		return shownChain{scope: store.ScopeTeam, source: store.ScopeTeam, team: t.Name, in: in, noFixed: true}, nil
	}
	_, ok, err = d.ownScanList(ctx, store.ScopeGlobal, 0)
	if err != nil {
		return shownChain{}, err
	}
	if ok {
		c, err := d.globalScanShown(ctx)
		c.scope = store.ScopeTeam
		c.noFixed = true
		return c, err
	}
	c, err := d.teamShown(ctx, t)
	c.source, c.noFixed = sourceRepositoryChain, true
	return c, err
}

// --- GET, PUT /api/admin/security/chain ---

// adminScanChoices are the entries an admin may put in the scan list: every
// global entry, the config file's too.
func (d *Dashboard) adminScanChoices() []instances.Model {
	out := []instances.Model{}
	return append(out, d.registry.GlobalModels()...)
}

func (d *Dashboard) writeAdminScanChain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := d.globalScanShown(ctx)
	if err != nil {
		d.failed(w, r, "reading the scan list", err)
		return
	}
	if err := d.chainViewLimits(ctx, &c.in, 0); err != nil {
		d.failed(w, r, "reading the model limits", err)
		return
	}
	teams, err := d.teamNames(ctx)
	if err != nil {
		d.failed(w, r, "listing teams", err)
		return
	}
	writeJSON(w, http.StatusOK, d.chainView(c, d.adminScanChoices(), teams, adminClears))
}

func (d *Dashboard) getAdminScanChain(w http.ResponseWriter, r *http.Request) {
	d.writeAdminScanChain(w, r)
}

// putAdminScanChain saves the admin's scan list: global entries, any of
// them, at most 5. No entries clears it.
func (d *Dashboard) putAdminScanChain(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	refs, msg := decodeChain(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	in, err := d.chainEntries(ctx)
	if err != nil {
		d.failed(w, r, "reading the models", err)
		return
	}
	if msg := checkEntries(refs, d.adminScanChoices(), in.Entries); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if !d.saveChainOf(ctx, w, store.ChainScan, store.Chain{Scope: store.ScopeGlobal, Entries: refs, SavedByAdmin: true}) {
		return
	}
	d.Log.Info("dashboard: model chain changed", "chain", "security scan global", "by", se.Username)
	d.audit(ctx, se, "chain_changed", "", "", scanAudit("global", refs, in.Entries))
	d.writeAdminScanChain(w, r)
}

// --- GET, PUT /api/teams/{id}/security/chain ---

func (d *Dashboard) writeTeamScanChain(w http.ResponseWriter, r *http.Request, se Session, t store.Team, role Role) {
	ctx := r.Context()
	c, err := d.teamScanShown(ctx, t)
	if err != nil {
		d.failed(w, r, "reading the team's scan list", err)
		return
	}
	if err := d.chainViewLimits(ctx, &c.in, t.ID); err != nil {
		d.failed(w, r, "reading the model limits", err)
		return
	}
	teams, err := d.teamNames(ctx)
	if err != nil {
		d.failed(w, r, "listing teams", err)
		return
	}
	var choices []instances.Model
	clears := func(store.EntryRef) bool { return false }
	if role >= RoleMaintainer {
		choices, clears = d.teamChoices(t.ID), teamClears(se.Admin, t.ID, c.in)
	}
	writeJSON(w, http.StatusOK, d.chainView(c, choices, teams, clears))
}

func (d *Dashboard) getTeamScanChain(w http.ResponseWriter, r *http.Request) {
	t, role, ok := d.teamFor(w, r, RoleViewer)
	if !ok {
		return
	}
	d.writeTeamScanChain(w, r, session(r), t, role)
}

// putTeamScanChain saves the team's scan list, with the entries a team chain
// may hold. No entries clears it.
func (d *Dashboard) putTeamScanChain(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	t, role, ok := d.teamFor(w, r, RoleMaintainer)
	if !ok {
		return
	}
	refs, msg := decodeChain(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	in, err := d.chainEntries(ctx)
	if err != nil {
		d.failed(w, r, "reading the models", err)
		return
	}
	if msg := checkEntries(refs, d.teamChoices(t.ID), in.Entries); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if !d.saveChainOf(ctx, w, store.ChainScan, store.Chain{Scope: store.ScopeTeam, TeamID: t.ID, Entries: refs, SavedByAdmin: se.Admin}) {
		return
	}
	d.Log.Info("dashboard: model chain changed", "chain", "security scan team", "team", t.ID, "by", se.Username)
	d.audit(ctx, se, "chain_changed", "", "", scanAudit("team "+t.Name, refs, in.Entries))
	d.writeTeamScanChain(w, r, se, t, role)
}
