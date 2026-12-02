package dashboard

import (
	"fmt"
	"net/http"

	"github.com/gopaytech/pergent.sh/internal/security"
)

func (d *Dashboard) getSecurityScansSwitch(w http.ResponseWriter, r *http.Request) {
	on, err := d.Store.SecurityScansEnabled(r.Context())
	if err != nil {
		d.failed(w, r, "reading the security scan switch", err)
		return
	}
	writeJSON(w, http.StatusOK, SecurityScansSwitchView{Enabled: on})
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
	writeJSON(w, http.StatusOK, SecurityScansSwitchView{Enabled: on})
}
