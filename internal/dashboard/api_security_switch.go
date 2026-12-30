package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/security"
)

func (d *Dashboard) getSecurityScansSwitch(w http.ResponseWriter, r *http.Request) {
	d.writeSecurityScansSwitch(w, r)
}

// writeSecurityScansSwitch answers with the switch and the limit as stored.
func (d *Dashboard) writeSecurityScansSwitch(w http.ResponseWriter, r *http.Request) {
	on, err := d.Store.SecurityScansEnabled(r.Context())
	if err != nil {
		d.failed(w, r, "reading the security scan switch", err)
		return
	}
	n, err := d.Store.SecurityMaxRunning(r.Context())
	if err != nil {
		d.failed(w, r, "reading how many security scans may run", err)
		return
	}
	v := SecurityScansSwitchView{Enabled: on, MaxRunning: n, MaxRunningSet: n > 0, ConfigMaxRunning: d.cfg.Security.MaxRunning}
	if n == 0 {
		v.MaxRunning = v.ConfigMaxRunning
	}
	writeJSON(w, http.StatusOK, v)
}

// putSecurityScansLimit saves how many security scans may run at the same
// time; null goes back to the config file's value. The engine reads it before
// each start, so a higher number starts queued scans on its next pass, and a
// lower one stops no running scan. Saving the value it already has leaves no
// audit entry.
func (d *Dashboard) putSecurityScansLimit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxRunning json.RawMessage `json:"maxRunning"`
	}
	bad := fmt.Sprintf(`The body is {"maxRunning": n}, a whole number from 1 to %d, or null for the config file's value.`, config.MaxSecurityMaxRunning)
	if err := decodeStrict(r, &body); err != nil || body.MaxRunning == nil {
		writeError(w, http.StatusBadRequest, bad)
		return
	}
	n := 0
	if string(body.MaxRunning) != "null" {
		if err := json.Unmarshal(body.MaxRunning, &n); err != nil || n < 1 || n > config.MaxSecurityMaxRunning {
			writeError(w, http.StatusBadRequest, bad)
			return
		}
	}
	ctx, se := r.Context(), session(r)
	before, err := d.Store.SetSecurityMaxRunning(ctx, n, d.now())
	if err != nil {
		d.Log.Error("dashboard: saving how many security scans may run failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if before != n {
		d.Log.Info("dashboard: security scan limit changed", "by", se.Username, "from", limitText(before), "to", limitText(n))
		d.audit(ctx, se, "security_scans_limit", "", "", fmt.Sprintf("from=%s to=%s", limitText(before), limitText(n)))
	}
	d.writeSecurityScansSwitch(w, r)
}

// limitText is a stored limit in the log and the audit log.
func limitText(n int) string {
	if n == 0 {
		return "config"
	}
	return strconv.Itoa(n)
}

// putSecurityScansSwitch turns security scans on or off for every
// repository. Turning them off fails the queued scans. Setting the value it
// already has changes nothing and leaves no audit entry.
func (d *Dashboard) putSecurityScansSwitch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeStrict(r, &body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "The body is {\"enabled\": true|false}.")
		return
	}
	on := *body.Enabled
	ctx, se := r.Context(), session(r)
	changed, failed, err := d.Store.SetSecurityScansEnabled(ctx, on, security.ErrDisabled.Error(), d.now())
	if err != nil {
		d.Log.Error("dashboard: saving the security scan switch failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if changed {
		action := "security_scans_enabled"
		if !on {
			action = "security_scans_disabled"
		}
		d.Log.Info("dashboard: security scan switch changed", "by", se.Username, "enabled", on, "queued_failed", failed)
		d.audit(ctx, se, action, "", "", fmt.Sprintf("queued_failed=%d", failed))
	}
	d.writeSecurityScansSwitch(w, r)
}
