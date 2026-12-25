package dashboard

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	defaultUsageDays = 30
	maxUsageDays     = 90
	// usageMRLimit is how many merge requests a repository's usage lists.
	usageMRLimit = 1000
	// usageTenantLimit is how many tenants a client's usage lists: a caller
	// makes as many as it likes.
	usageTenantLimit = 100

	msgBadUsageDays     = "days must be a number from 1 to 90"
	msgUsageBothForms   = "give days, or from and to, not both"
	msgUsageDatesPair   = "from and to go together: give both or neither"
	msgUsageDateForm    = "from and to must be dates as YYYY-MM-DD"
	msgUsageDatesOrder  = "from must be on or before to"
	msgUsageDatesFuture = "to cannot be after today (UTC)"
	msgUsageDatesLong   = "choose at most 90 days"
	msgTeamUsageRead    = "only maintainers of this team see its usage"
)

// usageTokens is t as the views carry it.
func usageTokens(t store.TokenSum) UsageTokensView {
	return UsageTokensView{In: t.In, Out: t.Out, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite,
		Reasoning: t.Reasoning, Unknown: t.Unknown, Prompt: t.Prompt(), Output: t.Output(), Total: t.Total()}
}

// usageSince is midnight UTC of the day days-1 days before now's UTC day: the
// first day of "the last days", which count today as the last one.
func usageSince(now time.Time, days int) time.Time {
	today := now.UTC().Truncate(day)
	return today.Add(-time.Duration(days-1) * day)
}

// usagePeriod reads the period of a usage request: days (default 30), or from
// and to, both days in full in UTC. days is the number of days in it.
// problem is the text of the 400, empty when all is well. With days, the
// period ends at the midnight after today, so it has no day in the future.
func usagePeriod(r *http.Request, now time.Time) (p store.Period, days int, problem string) {
	q := r.URL.Query()
	hasFrom, hasTo := q.Has("from"), q.Has("to")
	if !hasFrom && !hasTo {
		n, ok := parseDays(r, defaultUsageDays, maxUsageDays)
		if !ok {
			return store.Period{}, 0, msgBadUsageDays
		}
		return store.Period{Since: usageSince(now, n), Until: now.UTC().Truncate(day).Add(day)}, n, ""
	}
	if q.Has("days") {
		return store.Period{}, 0, msgUsageBothForms
	}
	if hasFrom != hasTo {
		return store.Period{}, 0, msgUsageDatesPair
	}
	from, errFrom := time.Parse(time.DateOnly, q.Get("from"))
	to, errTo := time.Parse(time.DateOnly, q.Get("to"))
	// A year before 1970 is no usage date, and to=0000-12-31 would end the
	// period at the zero time, which store.Period reads as no end.
	if errFrom != nil || errTo != nil || from.Year() < 1970 || to.Year() < 1970 {
		return store.Period{}, 0, msgUsageDateForm
	}
	if from.After(to) {
		return store.Period{}, 0, msgUsageDatesOrder
	}
	if to.After(now.UTC().Truncate(day)) {
		return store.Period{}, 0, msgUsageDatesFuture
	}
	n := int(to.Sub(from)/day) + 1
	if n > maxUsageDays {
		return store.Period{}, 0, msgUsageDatesLong
	}
	return store.Period{Since: from, Until: to.Add(day)}, n, ""
}

// usageDays is the days entries from since, oldest first. A day with no row
// has no tokens, so a chart shows every day of its period.
func usageDays(rows []store.DayUsage, since time.Time, days int) []UsageDayView {
	byDay := make(map[string]store.TokenSum, len(rows))
	for _, d := range rows {
		byDay[d.Day.UTC().Format(time.DateOnly)] = d.Tokens
	}
	out := make([]UsageDayView, 0, days)
	for i := range days {
		name := since.UTC().Add(time.Duration(i) * day).Format(time.DateOnly)
		out = append(out, UsageDayView{Day: name, Tokens: usageTokens(byDay[name])})
	}
	return out
}

func usageNamed(rows []store.NamedUsage) []UsageNamedView {
	out := make([]UsageNamedView, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageNamedView{Provider: r.Provider, Name: r.Name, Tokens: usageTokens(r.Tokens), Runs: r.Runs, Failed: r.Failed})
	}
	return out
}

// cutMRs is the first limit of mrs, and whether there were more.
func cutMRs(mrs []store.MRUsage, limit int) ([]store.MRUsage, bool) {
	if len(mrs) > limit {
		return mrs[:limit], true
	}
	return mrs, false
}

// --- GET /api/admin/usage ---

// usageOverview serves what every repository used in the last days: the
// totals, each day, the repositories busiest first, those switched off since
// and those of a removed instance too, the API clients busiest first, and the
// Tests of knowledge sources. The total of the tokens is these three, which is
// what the daily chart adds up to.
func (d *Dashboard) usageOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	period, days, problem := usagePeriod(r, d.now())
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	repos, err := d.Store.UsageByRepository(ctx, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	clients, err := d.Store.UsageByAPIClient(ctx, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	tests, err := d.Store.UsageOfSourceTests(ctx, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	models, err := d.Store.UsageByModelAll(ctx, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	daily, err := d.Store.UsageDaily(ctx, period, "", 0)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	on, err := d.Repos.ListAll(ctx)
	if err != nil {
		d.failed(w, r, "listing repositories", err)
		return
	}
	switchedOn := byProject(on)

	out := UsageOverviewView{Days: days, Daily: usageDays(daily, period.Since, days), Repositories: make([]UsageRepositoryRowView, 0, len(repos)),
		Clients: make([]UsageClientView, 0, len(clients)), Models: usageNamed(models)}
	var total store.TokenSum
	for _, u := range repos {
		e, there := switchedOn[repoKey(u.Instance, u.ProjectPath)]
		out.Repositories = append(out.Repositories, UsageRepositoryRowView{Instance: u.Instance, Project: u.ProjectPath,
			SwitchedOn: there && !e.Paused, Paused: there && e.Paused, Tokens: usageTokens(u.Tokens), Reviews: u.Reviews,
			GlobalTokens: u.GlobalTokens, TeamTokens: u.TeamTokens})
		total.Add(u.Tokens)
		// A run belongs to one repository, so the counts add up.
		out.Reviews += u.Reviews
	}
	for _, c := range clients {
		v := UsageClientView{Name: c.Name, Tokens: usageTokens(c.Tokens), Reviews: c.Reviews,
			Tenants: make([]UsageTenantView, 0, min(len(c.Tenants), usageTenantLimit))}
		for i, t := range c.Tenants {
			if i == usageTenantLimit {
				v.MoreTenants = len(c.Tenants) - usageTenantLimit
				break
			}
			v.Tenants = append(v.Tenants, UsageTenantView{Tenant: t.Tenant, Tokens: usageTokens(t.Tokens), Reviews: t.Reviews})
		}
		out.Clients = append(out.Clients, v)
		total.Add(c.Tokens)
		out.Reviews += c.Reviews
	}
	total.Add(tests)
	out.Tokens, out.Tests = usageTokens(total), usageTokens(tests)
	writeJSON(w, http.StatusOK, out)
}

// --- GET /api/teams/{id}/usage ---

// teamUsage serves what the repositories team {id} owned, and the Tests of its
// knowledge sources, used in the last days (TeamUsageView): only the rows
// written while the team owned them. 404 for a non-member, 403 for a viewer, as
// teamLimits.
func (d *Dashboard) teamUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, role, ok := d.teamFor(w, r, RoleViewer)
	if !ok {
		return
	}
	if role < RoleMaintainer {
		writeError(w, http.StatusForbidden, msgTeamUsageRead)
		return
	}
	period, days, problem := usagePeriod(r, d.now())
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	u, err := d.Store.TeamUsage(ctx, t.ID, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	start, found, err := d.Store.OwnerTeamUsageStart(ctx)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	out := TeamUsageView{Days: days, Tokens: usageTokens(u.Tokens), Tests: usageTokens(u.Tests), Reviews: u.Reviews, Daily: usageDays(u.Daily, period.Since, days),
		Repositories: make([]TeamUsageRepoView, 0, len(u.Repos)), Models: usageNamed(u.Models),
		PartialRange: found && period.Since.Before(start)}
	for _, repo := range u.Repos {
		out.Repositories = append(out.Repositories, TeamUsageRepoView{Instance: repo.Instance, Project: repo.ProjectPath,
			Tokens: usageTokens(repo.Tokens), Reviews: repo.Reviews})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- GET /api/repositories/{instance}/{project...}/usage ---

// repositoryUsage serves repo's usage in the last days. Only admins may read
// it: anyone else gets the 404 of a repository that is not there.
func (d *Dashboard) repositoryUsage(w http.ResponseWriter, r *http.Request, se Session, repo settings.Effective) {
	if !se.Admin {
		notFound(w)
		return
	}
	period, days, problem := usagePeriod(r, d.now())
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	ctx := r.Context()
	// The platform and the address are known without usage.
	inst, _ := d.registry.Get(repo.Instance)
	out := UsageRepositoryView{Platform: repo.Platform, WebURL: repoWebURL(inst, repo.Project), Days: days, Daily: usageDays(nil, period.Since, days), Skills: []UsageNamedView{}, Models: []UsageNamedView{},
		MergeRequests: []UsageMRView{}, Outliers: []UsageOutlierView{}}
	// A repository the platform hasn't told us the ID of has no usage.
	id, found, err := d.projectID(ctx, se, repo.Instance, repo.Project)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, out)
		return
	}
	daily, err := d.Store.UsageDaily(ctx, period, repo.Instance, id)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	skills, err := d.Store.UsageBySkill(ctx, repo.Instance, id, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	models, err := d.Store.UsageByModel(ctx, repo.Instance, id, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	// One more than the limit tells whether the list was cut.
	mrs, err := d.Store.UsageByMR(ctx, repo.Instance, id, period, usageMRLimit+1)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	mrs, out.MoreMergeRequests = cutMRs(mrs, usageMRLimit)
	if out.Reviews, err = d.Store.UsageReviews(ctx, repo.Instance, id, period); err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	wasted, err := d.Store.UsageWasted(ctx, repo.Instance, id, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	cost, err := d.Store.UsageCostPerReview(ctx, repo.Instance, id, period)
	if err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}
	if out.GlobalTokens, out.TeamTokens, err = d.Store.UsageBySource(ctx, repo.Instance, id, period); err != nil {
		d.failed(w, r, "reading usage", err)
		return
	}

	out.Daily, out.Skills, out.Models = usageDays(daily, period.Since, days), usageNamed(skills), usageNamed(models)
	for _, m := range mrs {
		models := make([]UsageModelView, 0, len(m.Models))
		for _, u := range m.Models {
			models = append(models, UsageModelView{Provider: u.Provider, Model: u.Model})
		}
		out.MergeRequests = append(out.MergeRequests, UsageMRView{IID: m.IID, Title: m.Title, WebURL: safeURL(m.WebURL),
			Tokens: usageTokens(m.Tokens), Reviews: m.Reviews, Models: models})
	}
	out.Wasted = UsageWastedView{Failed: usageTokens(wasted.Failed), Reruns: usageTokens(wasted.Reruns),
		RerunCount: wasted.RerunCount, NoResult: wasted.NoResult, Superseded: wasted.Superseded}
	out.FullMedian, out.IncrementalMedian = cost.FullMedian, cost.IncrementalMedian
	for _, o := range cost.Outliers {
		out.Outliers = append(out.Outliers, UsageOutlierView{RunID: o.RunID, IID: o.IID, Incremental: o.Incremental,
			Total: o.Total, At: o.At.UTC().Format(time.RFC3339)})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- GET /api/admin/usage.csv ---

// maxUsageCSVRows is the most rows an export holds. A longer one ends there,
// without a mark: 90 days of a busy installation is far below it.
const maxUsageCSVRows = 200000

const msgBadUsageRepository = "instance and project go together: give both or neither"

// usageCSVHeader is the first row of an export.
var usageCSVHeader = []string{"reported_at", "instance", "repository", "merge_request", "trigger", "incremental", "model",
	"skill", "verdict", "tokens_in", "tokens_out", "cache_read", "cache_write", "reasoning", "findings", "blocking", "provider",
	"source", "tokens"}

// rowTokens is all the tokens of a usage row: a count pergent did not report
// is 0.
func rowTokens(u store.UsageRow) int64 {
	n := u.In + u.Out
	for _, c := range []*int64{u.CacheRead, u.CacheWrite, u.Reasoning} {
		if c != nil {
			n += *c
		}
	}
	return n
}

// csvCell keeps a spreadsheet from reading a cell as a formula.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// optionalCount is a count the Job may not have reported: "" when it didn't.
func optionalCount(n *int64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatInt(*n, 10)
}

// usageCSV exports what each skill of each run used in the last days, one row
// a run and skill and one a lookup, oldest first, for every repository or for the
// one given by instance and project; provider and source (whose key paid) come
// last, so the others keep their places. A row holds no title and no text a person
// wrote, and no dismissal: those belong to a change. The rows go out as the
// database sends them.
func (d *Dashboard) usageCSV(w http.ResponseWriter, r *http.Request) {
	ctx, se := r.Context(), session(r)
	period, days, problem := usagePeriod(r, d.now())
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	instance, project := r.URL.Query().Get("instance"), r.URL.Query().Get("project")
	if (instance == "") != (project == "") {
		writeError(w, http.StatusBadRequest, msgBadUsageRepository)
		return
	}
	var projectID int64
	// A repository the platform hasn't told us the ID of has no usage: a
	// header alone.
	noUsage := false
	if instance != "" {
		var found bool
		var err error
		if projectID, found, err = d.projectID(ctx, se, instance, project); err == nil && !found {
			// Switching a repository off deletes its project but not its
			// usage, so the usage names the repository too.
			projectID, found, err = d.Store.UsageProjectID(ctx, instance, project)
		}
		if err != nil {
			d.failed(w, r, "exporting usage", err)
			return
		}
		noUsage = !found
	}

	name := fmt.Sprintf("pergent-usage-%dd.csv", days)
	if r.URL.Query().Has("from") {
		name = fmt.Sprintf("pergent-usage-%s-to-%s.csv", period.Since.Format(time.DateOnly), period.Until.Add(-day).Format(time.DateOnly))
	}
	out := csv.NewWriter(w)
	started := false
	start := func() error {
		if started {
			return nil
		}
		started = true
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
		return out.Write(usageCSVHeader)
	}
	if !noUsage {
		err := d.Store.UsageRows(ctx, period, instance, projectID, maxUsageCSVRows, func(u store.UsageRow) error {
			if err := start(); err != nil {
				return err
			}
			return out.Write([]string{
				u.ReportedAt.UTC().Format(time.RFC3339), csvCell(u.Instance), csvCell(u.Project),
				// A merge request's number is a number, not text.
				strconv.FormatInt(u.MR, 10), csvCell(u.Trigger), strconv.FormatBool(u.Incremental), csvCell(u.Model),
				csvCell(u.Skill), csvCell(u.Verdict), strconv.FormatInt(u.In, 10), strconv.FormatInt(u.Out, 10),
				optionalCount(u.CacheRead), optionalCount(u.CacheWrite), optionalCount(u.Reasoning),
				strconv.Itoa(u.Findings), strconv.Itoa(u.Blocking), csvCell(u.Provider), csvCell(u.Source),
				strconv.FormatInt(rowTokens(u), 10)})
		})
		if err != nil {
			if ctx.Err() != nil {
				return // the download was cancelled
			}
			if !started {
				d.failed(w, r, "exporting usage", err)
				return
			}
			// The file is begun, and whether any of it has left depends on
			// the writer's buffer, so the status can't be changed to an
			// error. End the response without its last chunk, so that the
			// download fails either way instead of passing for a whole file.
			d.Log.Error("dashboard: exporting usage failed", "path", r.URL.Path, "error", err.Error())
			panic(http.ErrAbortHandler)
		}
	}
	if err := start(); err == nil {
		out.Flush()
	}
}
