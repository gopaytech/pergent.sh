package dashboard

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"unicode"

	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	msgBadSubstrate = `the body must be {"enabled": true|false, "atespace": ..., "address": ..., "callbackUrl": ..., "workerLabels": {...}}`
	// These head the list of reasons of a 400.
	msgSubstrateOnRefused = "Substrate was not turned on and nothing was saved. Fix these problems first."
	msgSubstrateBadValues = "Nothing was saved. Fix these values first."
	// msgSubstrateNoCluster is the one reason when the dashboard has no way to
	// check the cluster, as in a test with no cluster.
	msgSubstrateNoCluster = "Substrate can't be checked here: pergent.sh has no access to a cluster."

	// maxWorkerLabels and maxLabelBytes bound the worker labels. They are
	// wide: they keep a body small, and Substrate has the last word.
	maxWorkerLabels = 50
	maxLabelBytes   = 253
	maxAtespace     = 253

	msgBadAtespace = "The atespace must have no spaces and at most 253 characters."
	msgBadLabels   = "The worker labels are at most 50, each with a name and a value of at most 253 characters, and no empty name."
)

func (d *Dashboard) substrateRoutes(mux *http.ServeMux) {
	d.adminRoute(mux, "GET /api/admin/substrate", d.getSubstrate)
	d.adminRoute(mux, "PUT /api/admin/substrate", d.putSubstrate)
}

// problemsOf are the reasons the switch can't go on for v, which has its
// defaults filled in. Without a way to check the cluster it can't go on.
func (d *Dashboard) problemsOf(ctx context.Context, v store.SubstrateSettings) []string {
	if d.substrateProblems == nil {
		return []string{msgSubstrateNoCluster}
	}
	return d.substrateProblems(ctx, v)
}

// substrateView is the card for the stored settings v. problems are the
// reasons the stored values would not let the switch go on now.
func (d *Dashboard) substrateView(v store.SubstrateSettings, problems []string) SubstrateView {
	labels := maps.Clone(v.WorkerLabels)
	if labels == nil {
		labels = map[string]string{}
	}
	if problems == nil {
		problems = []string{}
	}
	return SubstrateView{Enabled: v.Enabled, Address: v.Address, Atespace: v.Atespace, CallbackURL: v.CallbackURL,
		WorkerLabels: labels, DefaultAddress: store.DefaultSubstrateAddress, DefaultCallbackURL: strings.TrimSpace(d.cfg.CallbackURL),
		JobsNamespace: d.cfg.Jobs.Namespace, Problems: problems}
}

// getSubstrate shows the stored card with the defaults and, as problems, what
// would stop the switch now: also when it is on, so an admin sees that
// something broke later.
func (d *Dashboard) getSubstrate(w http.ResponseWriter, r *http.Request) {
	v, err := d.Store.SubstrateSettings(r.Context())
	if err != nil {
		d.failed(w, r, "reading the Substrate settings", err)
		return
	}
	writeJSON(w, http.StatusOK, d.substrateView(v, d.problemsOf(r.Context(), v.WithDefaults(d.cfg.CallbackURL))))
}

// fieldProblems are the reasons v can't be stored at all, even with the
// switch off: a value that does not parse. A field left empty is fine here.
func fieldProblems(v store.SubstrateSettings) []string {
	p := v
	if p.Atespace == "" {
		p.Atespace = "x"
	}
	if p.Address == "" {
		p.Address = store.DefaultSubstrateAddress
	}
	if p.CallbackURL == "" {
		p.CallbackURL = "https://pergent.example.com"
	}
	reasons := p.Check()
	if len(v.Atespace) > maxAtespace || strings.IndexFunc(v.Atespace, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		reasons = append(reasons, msgBadAtespace)
	}
	if len(v.WorkerLabels) > maxWorkerLabels {
		reasons = append(reasons, msgBadLabels)
	} else {
		for k, val := range v.WorkerLabels {
			if k == "" || len(k) > maxLabelBytes || len(val) > maxLabelBytes {
				reasons = append(reasons, msgBadLabels)
				break
			}
		}
	}
	return reasons
}

// changedSubstrateFields names the fields that differ, never their values.
func changedSubstrateFields(before, after store.SubstrateSettings) []string {
	var out []string
	if before.Address != after.Address {
		out = append(out, "address")
	}
	if before.Atespace != after.Atespace {
		out = append(out, "atespace")
	}
	if before.CallbackURL != after.CallbackURL {
		out = append(out, "callbackUrl")
	}
	if !maps.Equal(before.WorkerLabels, after.WorkerLabels) {
		out = append(out, "workerLabels")
	}
	return out
}

func writeSubstrateProblems(w http.ResponseWriter, msg string, problems []string) {
	writeJSON(w, http.StatusBadRequest, SubstrateProblemsView{Error: msg, Problems: problems})
}

// putSubstrate saves the card. It is a full replace: a field left out is
// empty. A save with the switch on is checked as turning it on is: every
// problem is listed at once, and nothing is stored. With the switch off the
// fields are stored even when incomplete, but a value that does not parse is
// refused. Each change is audited, and a save that changes nothing is not.
func (d *Dashboard) putSubstrate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled      *bool             `json:"enabled"`
		Address      string            `json:"address"`
		Atespace     string            `json:"atespace"`
		CallbackURL  string            `json:"callbackUrl"`
		WorkerLabels map[string]string `json:"workerLabels"`
	}
	if err := decodeStrict(r, &body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, msgBadSubstrate)
		return
	}
	ctx, se := r.Context(), session(r)
	v := store.SubstrateSettings{Enabled: *body.Enabled, Address: strings.TrimSpace(body.Address),
		Atespace: strings.TrimSpace(body.Atespace), CallbackURL: strings.TrimSpace(body.CallbackURL)}
	if len(body.WorkerLabels) > 0 {
		v.WorkerLabels = body.WorkerLabels
	}
	if reasons := fieldProblems(v); len(reasons) > 0 {
		writeSubstrateProblems(w, msgSubstrateBadValues, reasons)
		return
	}
	if v.Enabled {
		if reasons := d.problemsOf(ctx, v.WithDefaults(d.cfg.CallbackURL)); len(reasons) > 0 {
			writeSubstrateProblems(w, msgSubstrateOnRefused, reasons)
			return
		}
	}
	before, err := d.Store.SaveSubstrateSettings(ctx, v, d.now())
	if err != nil {
		d.Log.Error("dashboard: saving the Substrate settings failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if before.Enabled != v.Enabled {
		action := "substrate_enabled"
		if !v.Enabled {
			action = "substrate_disabled"
		}
		d.Log.Info("dashboard: Substrate switch changed", "by", se.Username, "enabled", v.Enabled)
		d.audit(ctx, se, action, "", "", "")
	}
	if fields := changedSubstrateFields(before, v); len(fields) > 0 {
		d.Log.Info("dashboard: Substrate settings changed", "by", se.Username, "fields", fields)
		d.audit(ctx, se, "substrate_settings", "", "", strings.Join(fields, ", "))
	}
	// A save with the switch on had no problem. With it off, say what would
	// stop it now.
	var problems []string
	if !v.Enabled {
		problems = d.problemsOf(ctx, v.WithDefaults(d.cfg.CallbackURL))
	}
	writeJSON(w, http.StatusOK, d.substrateView(v, problems))
}
