package metrics

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// dashboardFile is the example Grafana dashboard in the docs.
const dashboardFile = "../../docs/grafana/pergent-sh.json"

// dashboardExprs returns every query of the dashboard's panels.
func dashboardExprs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(dashboardFile)
	if err != nil {
		t.Fatal(err)
	}
	// A collapsed row holds its panels itself.
	type panel struct {
		Targets []struct {
			Expr string `json:"expr"`
		} `json:"targets"`
		Panels []panel `json:"panels"`
	}
	var d panel
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("%s: %v", dashboardFile, err)
	}
	var out []string
	var read func(panel)
	read = func(p panel) {
		for _, q := range p.Targets {
			out = append(out, q.Expr)
		}
		for _, in := range p.Panels {
			read(in)
		}
	}
	read(d)
	if len(out) == 0 {
		t.Fatal("the dashboard has no queries")
	}
	return out
}

// The dashboard asks only for metrics pergent.sh serves, and uses every one.
func TestDashboardNamesRealMetrics(t *testing.T) {
	used := map[string]bool{}
	for _, expr := range dashboardExprs(t) {
		for _, m := range regexp.MustCompile(`pergent_[a-z_]+`).FindAllString(expr, -1) {
			if !slices.Contains(names, m) {
				t.Errorf("%s isn't a metric pergent.sh serves: %s", m, expr)
			}
			used[m] = true
		}
	}
	for _, n := range names {
		if !used[n] {
			t.Errorf("no panel uses %s", n)
		}
	}
}

// Switching a repository off moves its whole count to "(switched off)", which
// increase() reads as a burst of usage: no query counts that series. The API
// metrics have a client label and no repository, so they are left to the next
// test; the model chains' metrics name entries and no repository, and the
// missed-push count names only the instance.
func TestDashboardLeavesOutSwitchedOff(t *testing.T) {
	for _, expr := range dashboardExprs(t) {
		for _, sel := range regexp.MustCompile(`pergent_[a-z_]+\{[^}]*\}`).FindAllString(expr, -1) {
			if strings.HasPrefix(sel, "pergent_api_") || strings.HasPrefix(sel, "pergent_model_") ||
				strings.HasPrefix(sel, MissedPushesTotal+"{") {
				continue
			}
			if !strings.Contains(sel, `repository!="(switched off)"`) {
				t.Errorf("selector counts (switched off): %s", sel)
			}
		}
		if regexp.MustCompile(`pergent_[a-z_]+(\[|\)|\s|$)`).MatchString(expr) {
			t.Errorf("a metric with no selector: %s", expr)
		}
	}
}

// joined is a selector with its pods joined: each pod that led has series of
// its own with the same totals. "without" keeps every other label, so two
// installs in one Prometheus stay apart by their namespace, service or job.
const joined = `max without \(pod, instance, node, pod_template_hash\) \(pergent_[a-z_]+\{[^}]*\}\)`

// With several pods a total is in the series of each pod that led, so a query
// that reads the series of the pods apart counts it more than once. Every
// query joins the pods first, and increase() reads the joined series.
func TestDashboardJoinsThePods(t *testing.T) {
	join := regexp.MustCompile(joined)
	increase := regexp.MustCompile(`increase\(` + joined + `\[\$__(range|interval):1m\]\)`)
	for _, expr := range dashboardExprs(t) {
		if rest := join.ReplaceAllString(expr, ""); strings.Contains(rest, "pergent_") {
			t.Errorf("a query reads the series of each pod apart: %s", expr)
		}
		if rest := increase.ReplaceAllString(expr, ""); regexp.MustCompile(`increase|rate\(`).MatchString(rest) {
			t.Errorf("a query counts before it joins the pods: %s", expr)
		}
	}
}

// The API metrics are by client: a query asks for a client and never filters
// by the repository labels they do not have, and none names a tenant.
func TestDashboardAPIQueriesUseClient(t *testing.T) {
	n := 0
	for _, expr := range dashboardExprs(t) {
		if !strings.Contains(expr, "pergent_api_") {
			continue
		}
		n++
		for _, bad := range []string{"repository", "platform_instance", "tenant", "$skill", "$model"} {
			if strings.Contains(expr, bad) {
				t.Errorf("an API query names %q: %s", bad, expr)
			}
		}
		if !strings.Contains(expr, "client=~") {
			t.Errorf("an API query has no client selector: %s", expr)
		}
	}
	if n == 0 {
		t.Error("the dashboard has no API query")
	}
}

// A total counts all 5 kinds (input, cache read, cache write, output and
// reasoning), so no token query filters on the input and output kinds.
func TestDashboardTokenPanelsCountEveryKind(t *testing.T) {
	for _, expr := range dashboardExprs(t) {
		if !regexp.MustCompile(`pergent_(api_)?tokens_total`).MatchString(expr) {
			continue
		}
		if strings.Contains(expr, `kind=~\"input|output\"`) || strings.Contains(expr, `kind=~"input|output"`) {
			t.Errorf("a token query leaves out cache and reasoning: %s", expr)
		}
	}
	b, err := os.ReadFile(dashboardFile)
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Panels []struct {
			Title string `json:"title"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, p := range d.Panels {
		titles = append(titles, p.Title)
	}
	if !slices.Contains(titles, "Prompt and output tokens") {
		t.Error(`no panel is titled "Prompt and output tokens"`)
	}
	if slices.Contains(titles, "Input and output tokens") {
		t.Error(`a panel is still titled "Input and output tokens"`)
	}
}
