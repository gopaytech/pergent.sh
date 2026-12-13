package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const substrateURL = "/api/admin/substrate"

// fakeProblems is a SubstrateProblems that answers the same list each
// time and records the settings it was asked about.
type fakeProblems struct {
	list  []string
	asked []store.SubstrateSettings
}

func (f *fakeProblems) fn(_ context.Context, v store.SubstrateSettings) []string {
	f.asked = append(f.asked, v)
	return slices.Clone(f.list)
}

func substrateBody(edit func(m map[string]any)) string {
	m := map[string]any{"enabled": false, "atespace": "team-a"}
	if edit != nil {
		edit(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// What the card refuses before it reads the store or the cluster: no
// database here.
func TestPutSubstrateRefusesBeforeTheStore(t *testing.T) {
	cfg := &config.Config{Dashboard: config.Dashboard{URL: dashboardURL}, CallbackURL: "https://pergent.example.com"}
	d := &Dashboard{cfg: cfg}
	put := func(body string) (int, SubstrateProblemsView) {
		rec := httptest.NewRecorder()
		d.putSubstrate(rec, httptest.NewRequest("PUT", substrateURL, strings.NewReader(body)))
		var v SubstrateProblemsView
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		return rec.Code, v
	}

	for name, body := range map[string]string{
		"no body":       ``,
		"no enabled":    `{"atespace":"a"}`,
		"enabled text":  `{"enabled":"yes"}`,
		"unknown field": `{"enabled":false,"ca":"x"}`,
		"labels list":   `{"enabled":false,"workerLabels":["a"]}`,
	} {
		if code, v := put(body); code != http.StatusBadRequest || v.Error != msgBadSubstrate {
			t.Errorf("%s: PUT = %d %q, want 400 %q", name, code, v.Error, msgBadSubstrate)
		}
	}

	// A value that does not parse is refused with the switch off too, and
	// every one is listed.
	code, v := put(substrateBody(func(m map[string]any) {
		m["address"] = "https://api.example.com"
		m["callbackUrl"] = "ftp://x"
		m["atespace"] = "has space"
	}))
	if code != http.StatusBadRequest || v.Error != msgSubstrateBadValues || len(v.Problems) != 3 {
		t.Errorf("bad values: PUT = %d %+v, want 400 with 3 problems", code, v)
	}
	for _, p := range v.Problems {
		if strings.Contains(p, "ftp") || strings.Contains(p, "https://api") || strings.Contains(p, "has space") {
			t.Errorf("problem %q repeats a value", p)
		}
	}

	// Too many labels, or a label that is not a Kubernetes label: the rules
	// of the store, so a save and a launch agree.
	many := map[string]string{}
	for i := 0; i <= store.MaxWorkerLabels; i++ {
		many[fmt.Sprintf("k%d", i)] = "v"
	}
	for name, labels := range map[string]any{"too many": many, "empty name": map[string]string{"": "v"},
		"long value": map[string]string{"a": strings.Repeat("v", 64)}, "space": map[string]string{"a b": "v"}} {
		code, v := put(substrateBody(func(m map[string]any) { m["workerLabels"] = labels }))
		if code != http.StatusBadRequest || len(v.Problems) != 1 || !strings.Contains(v.Problems[0], "worker label") {
			t.Errorf("labels %s: PUT = %d %+v", name, code, v)
		}
	}

	// The switch on lists the field problems and the cluster problems in one
	// answer, each once: a bad address, an empty atespace and a cluster
	// problem are 3 reasons.
	f := &fakeProblems{list: []string{"The cluster has no Substrate CA."}}
	d.substrateProblems = f.fn
	code, v = put(`{"enabled":true,"address":"https://x.example.com","atespace":""}`)
	if code != http.StatusBadRequest || v.Error != msgSubstrateOnRefused || len(v.Problems) != 3 {
		t.Errorf("on with 3 reasons: PUT = %d %+v", code, v)
	}
	// A checker that repeats the field reasons, as the real one does, adds
	// nothing twice.
	d.substrateProblems = func(_ context.Context, s store.SubstrateSettings) []string {
		return append(s.Check(), "The cluster has no Substrate CA.")
	}
	code, v = put(`{"enabled":true,"address":"https://x.example.com","atespace":""}`)
	if code != http.StatusBadRequest || len(v.Problems) != 3 {
		t.Errorf("on with a checker that repeats: PUT = %d %+v", code, v)
	}
	d.substrateProblems = nil

	// With no way to check the cluster the switch can't go on, and says why
	// in one reason.
	code, v = put(substrateBody(func(m map[string]any) { m["enabled"] = true }))
	if code != http.StatusBadRequest || v.Error != msgSubstrateOnRefused || !slices.Equal(v.Problems, []string{msgSubstrateNoCluster}) {
		t.Errorf("on with no checker: PUT = %d %+v", code, v)
	}
}

func TestChangedSubstrateFields(t *testing.T) {
	base := store.SubstrateSettings{Address: "a:1", Atespace: "t", CallbackURL: "https://c", WorkerLabels: map[string]string{"x": "y"}}
	for name, tc := range map[string]struct {
		after store.SubstrateSettings
		want  []string
	}{
		"same":           {base, nil},
		"switch only":    {store.SubstrateSettings{Enabled: true, Address: "a:1", Atespace: "t", CallbackURL: "https://c", WorkerLabels: map[string]string{"x": "y"}}, nil},
		"address":        {store.SubstrateSettings{Address: "b:1", Atespace: "t", CallbackURL: "https://c", WorkerLabels: map[string]string{"x": "y"}}, []string{"address"}},
		"labels removed": {store.SubstrateSettings{Address: "a:1", Atespace: "t", CallbackURL: "https://c"}, []string{"workerLabels"}},
		"all":            {store.SubstrateSettings{}, []string{"address", "atespace", "callbackUrl", "workerLabels"}},
		"label value":    {store.SubstrateSettings{Address: "a:1", Atespace: "t", CallbackURL: "https://c", WorkerLabels: map[string]string{"x": "z"}}, []string{"workerLabels"}},
	} {
		if got := changedSubstrateFields(base, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := changedSubstrateFields(store.SubstrateSettings{}, store.SubstrateSettings{WorkerLabels: map[string]string{}}); got != nil {
		t.Errorf("no labels against an empty map = %q, want none", got)
	}
}

// The refusal of "substrate" while the switch is off, and what it lets by.
func TestSubstrateRefused(t *testing.T) {
	sub, kube := ptr("substrate"), ptr("kubernetes")
	for name, tc := range map[string]struct {
		on        bool
		now, next *string
		want      bool
	}{
		"off, none to substrate":        {false, nil, sub, true},
		"off, kubernetes to substrate":  {false, kube, sub, true},
		"off, substrate stays":          {false, sub, sub, false},
		"off, substrate to kubernetes":  {false, sub, kube, false},
		"off, substrate to none":        {false, sub, nil, false},
		"off, none to kubernetes":       {false, nil, kube, false},
		"on, none to substrate":         {true, nil, sub, false},
		"off, no change of the backend": {false, nil, nil, false},
	} {
		if got := substrateRefused(tc.on, tc.now, tc.next); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// problemsOf asks the checker with the defaults the caller filled in, and
// with none it gives one reason.
func TestProblemsOf(t *testing.T) {
	d := &Dashboard{}
	if got := d.problemsOf(context.Background(), store.SubstrateSettings{}); !slices.Equal(got, []string{msgSubstrateNoCluster}) {
		t.Errorf("no checker: %q", got)
	}
	f := &fakeProblems{list: []string{"one", "two"}}
	d.substrateProblems = f.fn
	if got := d.problemsOf(context.Background(), store.SubstrateSettings{Atespace: "a"}); !slices.Equal(got, f.list) || len(f.asked) != 1 {
		t.Errorf("checker: %q, asked %d times", got, len(f.asked))
	}
}

// The card, end to end: admin only, the defaults next to the stored values,
// every problem at once, nothing stored when it is refused, an audit entry
// only for a change, and a stored switch that stays readable after it breaks.
// Needs a database.
func TestSubstrateSettingsAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(c *config.Config) {
		c.CallbackURL = "https://pergent.example.com"
		c.Jobs.Namespace = "pergent-jobs"
	})
	admin, user := e.sessionFor(e.ssoAdmin("boss@example.com")), e.sessionFor(e.sso("waiting@example.com"))
	probs := &fakeProblems{}
	e.d.substrateProblems = probs.fn

	wantCode(t, e.get(user, substrateURL), "user GET", http.StatusNotFound)
	wantCode(t, e.send(user, "PUT", substrateURL, substrateBody(nil)), "user PUT", http.StatusNotFound)

	// Nothing saved: empty values, the defaults beside them, the namespace.
	v := getJSON[SubstrateView](e, admin, substrateURL)
	if v.Enabled || v.Address != "" || v.Atespace != "" || v.CallbackURL != "" || v.WorkerLabels == nil || len(v.WorkerLabels) != 0 ||
		v.DefaultAddress != store.DefaultSubstrateAddress || v.DefaultCallbackURL != "https://pergent.example.com" ||
		v.JobsNamespace != "pergent-jobs" || v.Problems == nil {
		t.Errorf("empty card = %+v", v)
	}

	// Off: stored even when incomplete (no atespace), no audit for the switch.
	rec := e.send(admin, "PUT", substrateURL, `{"enabled":false,"address":"ate.example.com:443"}`)
	v = decode[SubstrateView](t, rec, "save off", http.StatusOK)
	if v.Enabled || v.Address != "ate.example.com:443" || v.Atespace != "" {
		t.Errorf("after save off = %+v", v)
	}
	if got := e.auditOf("substrate_settings"); len(got) != 1 || got[0].Detail != "address" {
		t.Errorf("audit after the first save = %+v", got)
	}
	if got := e.auditOf("substrate_enabled"); len(got) != 0 {
		t.Errorf("substrate_enabled = %+v, want none", got)
	}

	// On with problems: 400, every reason, nothing stored.
	probs.list = []string{"first problem.", "second problem."}
	rec = e.send(admin, "PUT", substrateURL, substrateBody(func(m map[string]any) { m["enabled"] = true }))
	wantCode(t, rec, "on with problems", http.StatusBadRequest)
	pv := decode[SubstrateProblemsView](t, rec, "problems", http.StatusBadRequest)
	if pv.Error != msgSubstrateOnRefused || !slices.Equal(pv.Problems, probs.list) {
		t.Errorf("400 body = %+v", pv)
	}
	if got, _ := e.st.SubstrateSettings(ctx); got.Enabled || got.Atespace != "" {
		t.Errorf("stored after a refusal = %+v, want nothing new", got)
	}
	// The checker got the defaults filled in.
	if last := probs.asked[len(probs.asked)-1]; last.CallbackURL != "https://pergent.example.com" || last.Atespace != "team-a" || !last.Enabled {
		t.Errorf("checker was asked %+v", last)
	}
	// GET shows the same problems for the stored (off) values.
	if v := getJSON[SubstrateView](e, admin, substrateURL); !slices.Equal(v.Problems, probs.list) {
		t.Errorf("GET problems = %q", v.Problems)
	}

	// On with no problem.
	probs.list = nil
	v = decode[SubstrateView](t, e.send(admin, "PUT", substrateURL, substrateBody(func(m map[string]any) {
		m["enabled"], m["address"], m["workerLabels"] = true, "ate.example.com:443", map[string]string{"pool": "fast"}
	})), "on", http.StatusOK)
	if !v.Enabled || v.Atespace != "team-a" || v.WorkerLabels["pool"] != "fast" || len(v.Problems) != 0 {
		t.Errorf("after on = %+v", v)
	}
	if got := e.auditOf("substrate_enabled"); len(got) != 1 {
		t.Errorf("substrate_enabled = %+v", got)
	}
	var details []string
	for _, a := range e.auditOf("substrate_settings") {
		details = append(details, a.Detail)
	}
	slices.Sort(details)
	if want := []string{"address", "atespace, workerLabels"}; !slices.Equal(details, want) {
		t.Errorf("substrate_settings details = %q, want %q", details, want)
	}

	// The same body again changes nothing and leaves no entry.
	wantCode(t, e.send(admin, "PUT", substrateURL, substrateBody(func(m map[string]any) {
		m["enabled"], m["address"], m["workerLabels"] = true, "ate.example.com:443", map[string]string{"pool": "fast"}
	})), "same again", http.StatusOK)
	if len(e.auditOf("substrate_enabled")) != 1 || len(e.auditOf("substrate_settings")) != 2 {
		t.Errorf("audit grew for a save that changed nothing")
	}

	// A save with the switch on is checked as turning it on: a change that
	// breaks it is refused and keeps the old values.
	probs.list = []string{"the CA is gone."}
	wantCode(t, e.send(admin, "PUT", substrateURL, substrateBody(func(m map[string]any) {
		m["enabled"], m["atespace"] = true, "team-b"
	})), "edit while on, broken", http.StatusBadRequest)
	if got, _ := e.st.SubstrateSettings(ctx); got.Atespace != "team-a" || !got.Enabled {
		t.Errorf("stored = %+v, want team-a and on", got)
	}
	// GET still answers, with the problem, while the switch is on.
	if v := getJSON[SubstrateView](e, admin, substrateURL); !v.Enabled || !slices.Equal(v.Problems, probs.list) {
		t.Errorf("GET while on and broken = %+v", v)
	}
	// Turning it off is always allowed, with the problem still there, and
	// does not ask the cluster.
	asked := len(probs.asked)
	v = decode[SubstrateView](t, e.send(admin, "PUT", substrateURL, substrateBody(func(m map[string]any) {
		m["enabled"], m["address"], m["workerLabels"] = false, "ate.example.com:443", map[string]string{"pool": "fast"}
	})), "off", http.StatusOK)
	if v.Enabled || len(probs.asked) != asked {
		t.Errorf("after off = %+v; the checker was asked %d more times", v, len(probs.asked)-asked)
	}
	if got := e.auditOf("substrate_disabled"); len(got) != 1 {
		t.Errorf("substrate_disabled = %+v", got)
	}
	// An audit entry names fields, never values.
	for _, a := range e.auditEntries() {
		if strings.HasPrefix(a.Action, "substrate_") && (strings.Contains(a.Detail, "team-a") || strings.Contains(a.Detail, "ate.example.com")) {
			t.Errorf("audit %s detail %q holds a value", a.Action, a.Detail)
		}
	}
}
