import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";

import { api, paths, type TeamUsageRepoView, type TeamUsageView, type UsageNamedView } from "../api";
import { ErrorBox, Loading, Tabs } from "../ui";
import { type UsageState, useUsageState } from "../usageState";
import { periodText, UsagePeriodSelect } from "./UsagePeriodSelect";
import { dash } from "./usageParts";
import { type UsageColumn, UsageTable, usageSortKeys, usageTextKeys } from "./UsageTable";
import { UsageTop } from "./UsageTop";

type View = "repositories" | "models";

const VIEWS: readonly View[] = ["repositories", "models"];
const TABS: [View, string][] = [
  ["repositories", "Repositories"],
  ["models", "Models"],
];

const repoName = (r: TeamUsageRepoView) => `${r.instance}/${r.project}`;

// repoColumns are the columns of the Repositories table. A repository links
// to its own page: a maintainer cannot open the admin usage page.
const repoColumns: UsageColumn<TeamUsageRepoView>[] = [
  {
    key: "name",
    label: "Repository",
    value: repoName,
    cell: (r) => (
      <Link className="text-primary hover:underline" to={paths.repo(r.instance, r.project)}>
        {repoName(r)}
      </Link>
    ),
  },
  { key: "reviews", label: "Reviews", value: (r) => r.reviews, num: true },
];

// modelColumns are the columns of the Models table. One model name can be
// there under two providers; a model with no provider shows a dash.
const modelColumns: UsageColumn<UsageNamedView>[] = [
  { key: "name", label: "Model", value: (m) => m.name },
  {
    key: "provider",
    label: "Provider",
    value: (m) => m.provider,
    cell: (m) => (m.provider === "" ? dash : m.provider),
  },
  { key: "runs", label: "Runs", value: (m) => m.runs, num: true },
];

// sortKeys are the keys the tables of this tab can sort by; textKeys are
// those of text, which sort A to Z first.
const sortKeys = [...new Set([...usageSortKeys(repoColumns), ...usageSortKeys(modelColumns)])];
const textKeys = [...new Set([...usageTextKeys(repoColumns), ...usageTextKeys(modelColumns)])];

// TeamUsage is the Usage tab of a team's page, for its maintainers and
// admins: the tokens of the reviews the team owns and of the Tests of its
// knowledge sources, the tokens per day, then a tab each for its repositories
// and its models. The period, the kinds, the view and the table's search, sort
// and page are in the address, beside the page's own tab=usage. The numbers are
// text only.
export default function TeamUsage({ team }: { team: number }) {
  const state = useUsageState(VIEWS, sortKeys, textKeys);
  const { period } = state;
  const data = useQuery({
    queryKey: ["team-usage", team, period],
    queryFn: () => api.get<TeamUsageView>(paths.apiTeamUsage(team, period)),
  });
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div className="text-muted-foreground text-sm">
          {`Tokens of the reviews in the repositories this team owns, and of the Tests of its knowledge sources: ${periodText(period)}. Days start at midnight UTC. A review counts on the team that owned the repository when it ran.`}
        </div>
        <div className="flex items-center gap-2">
          <UsagePeriodSelect period={period} onChange={state.setPeriod} />
        </div>
      </div>
      {data.isPending && <Loading />}
      {data.isError && <ErrorBox error={data.error} />}
      {data.isSuccess && <Body view={data.data} state={state} />}
    </>
  );
}

function Body({ view, state }: { view: TeamUsageView; state: UsageState<View> }) {
  const { kinds } = state;
  return (
    <div className="flex flex-col gap-4">
      {view.partialRange && <p className="text-muted-foreground text-sm">Counts reviews since v0.19.0</p>}
      <UsageTop
        tokens={view.tokens}
        tests={view.tests}
        reviews={view.reviews}
        daily={view.daily}
        kinds={kinds}
        onToggle={state.toggleKind}
        onAll={state.allKinds}
      />
      <div>
        <Tabs<View> tabs={TABS} value={state.view} onChange={state.setView} />
        <div role="tabpanel">
          {state.view === "repositories" && (
            <UsageTable
              key={state.view}
              label="Repositories"
              rows={view.repositories}
              rowKey={repoName}
              columns={repoColumns}
              state={state}
              search={{
                label: "Search repositories",
                placeholder: "Search repositories",
                text: repoName,
              }}
            />
          )}
          {state.view === "models" && (
            <UsageTable key={state.view} label="Models" rows={view.models} rowKey={(m) => `${m.provider}\0${m.name}`} columns={modelColumns} state={state} />
          )}
        </div>
      </div>
    </div>
  );
}
