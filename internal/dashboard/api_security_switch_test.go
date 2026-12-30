package dashboard

import (
	"net/http"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

func TestSecurityScansSwitchAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	admin, user := e.sessionFor(e.ssoAdmin("boss@example.com")), e.sessionFor(e.sso("waiting@example.com"))
	const path = "/api/admin/security-scans"

	wantCode(t, e.get(user, path), "user GET", http.StatusNotFound)
	wantCode(t, e.send(user, "PUT", path, `{"enabled":false}`), "user PUT", http.StatusNotFound)

	if v := getJSON[SecurityScansSwitchView](e, admin, path); !v.Enabled {
		t.Errorf("unset: %+v, want enabled", v)
	}
	queued, err := e.st.QueueSecurityScan(ctx, store.SecurityScanRequest{Instance: "main", Project: "acme/widgets",
		ProjectID: testID("acme/widgets"), Branch: "main", Commit: securityCommit, StartedBy: "maya", TimeoutSeconds: 3600},
		e.clock.now())
	if err != nil {
		t.Fatal(err)
	}

	v := decode[SecurityScansSwitchView](t, e.send(admin, "PUT", path, `{"enabled":false}`), "off", http.StatusOK)
	if v.Enabled {
		t.Errorf("after off: %+v", v)
	}
	if sc, err := e.st.SecurityScan(ctx, queued.ID); err != nil || sc.State != "failed" || sc.Reason != security.ErrDisabled.Error() {
		t.Errorf("queued scan after off = %+v, %v; want failed with the disabled reason", sc, err)
	}
	got := e.auditOf("security_scans_disabled")
	if len(got) != 1 || got[0].Detail != "queued_failed=1" {
		t.Errorf("audit after off = %+v", got)
	}
	if v := getJSON[SecurityScansSwitchView](e, admin, path); v.Enabled {
		t.Errorf("GET after off: %+v", v)
	}
	// The same value again changes nothing and leaves no entry.
	wantCode(t, e.send(admin, "PUT", path, `{"enabled":false}`), "off again", http.StatusOK)
	if got := e.auditOf("security_scans_disabled"); len(got) != 1 {
		t.Errorf("audit after off again = %+v", got)
	}

	v = decode[SecurityScansSwitchView](t, e.send(admin, "PUT", path, `{"enabled":true}`), "on", http.StatusOK)
	if !v.Enabled {
		t.Errorf("after on: %+v", v)
	}
	got = e.auditOf("security_scans_enabled")
	if len(got) != 1 || got[0].Detail != "queued_failed=0" {
		t.Errorf("audit after on = %+v", got)
	}

	// A body with no value, or a wrong one, must not flip the switch.
	for _, body := range []string{`{}`, `{"enabled":"no"}`} {
		rec := e.send(admin, "PUT", path, body)
		wantCode(t, rec, body, http.StatusBadRequest)
		if msg := errorOf(t, rec); msg != `The body is {"enabled": true|false}.` {
			t.Errorf("400 message for %s = %q", body, msg)
		}
	}
	if v := getJSON[SecurityScansSwitchView](e, admin, path); !v.Enabled {
		t.Errorf("after refusals: %+v", v)
	}
}

func TestSecurityScansLimitAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(c *config.Config) { c.Security.MaxRunning = 2 })
	admin, user := e.sessionFor(e.ssoAdmin("boss@example.com")), e.sessionFor(e.sso("waiting@example.com"))
	const get, put = "/api/admin/security-scans", "/api/admin/security-scans/limit"

	wantCode(t, e.send(user, "PUT", put, `{"maxRunning":4}`), "user PUT", http.StatusNotFound)
	unset := SecurityScansSwitchView{Enabled: true, MaxRunning: 2, ConfigMaxRunning: 2}
	if v := getJSON[SecurityScansSwitchView](e, admin, get); v != unset {
		t.Errorf("unset = %+v, want %+v", v, unset)
	}

	set := SecurityScansSwitchView{Enabled: true, MaxRunning: 4, MaxRunningSet: true, ConfigMaxRunning: 2}
	for _, name := range []string{"set", "the same value again"} {
		if v := decode[SecurityScansSwitchView](t, e.send(admin, "PUT", put, `{"maxRunning":4}`), name, http.StatusOK); v != set {
			t.Errorf("%s = %+v, want %+v", name, v, set)
		}
	}
	for _, body := range []string{`{}`, `{"maxRunning":0}`, `{"maxRunning":21}`, `{"maxRunning":1.5}`, `{"maxRunning":"2"}`} {
		wantCode(t, e.send(admin, "PUT", put, body), body, http.StatusBadRequest)
	}
	if v := getJSON[SecurityScansSwitchView](e, admin, get); v != set {
		t.Errorf("after refusals = %+v, want %+v", v, set)
	}
	if v := decode[SecurityScansSwitchView](t, e.send(admin, "PUT", put, `{"maxRunning":null}`), "null", http.StatusOK); v != unset {
		t.Errorf("after null = %+v, want %+v", v, unset)
	}

	got := map[string]int{}
	for _, a := range e.auditOf("security_scans_limit") {
		got[a.Detail]++
	}
	if len(got) != 2 || got["from=config to=4"] != 1 || got["from=4 to=config"] != 1 {
		t.Errorf("audit = %v, want one entry for each change", got)
	}
}
