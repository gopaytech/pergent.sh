package dashboard

import (
	"net/http"
	"testing"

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
