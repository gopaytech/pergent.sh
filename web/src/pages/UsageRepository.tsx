import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "react-router";

import { Card, CardAction, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import {
  api,
  isStatus,
  paths,
  safeHref,
  type Platform,
  type UsageDayView,
  type UsageModelView,
  type UsageMRView,
  type UsageNamedView,
  type UsageRepositoryView,
  type UsageTokensView,
} from "../api";
import { changeNumber, count, ErrorBox, ExternalLink, Loading, NotFound, PageHeader, Pill, platformName, Tabs } from "../ui";
import type { Kind } from "../usageKinds";
import { type UsageState, useUsageState } from "../usageState";
import { periodText, UsagePeriodSelect } from "./UsagePeriodSelect";
import { dash, DownloadLink, EmptyRow, num, reviewsText, sourceText, UsageCard, usageTable } from "./usageParts";
import { KindCells, KindHeads, type UsageColumn, UsageTable, usageSortKeys, usageTextKeys } from "./UsageTable";
import { UsageTop } from "./UsageTop";

type View = "changes" | "skills" | "models" | "cost";

const VIEWS: readonly View[] = ["changes", "skills", "models", "cost"];
const TABS: [View, string][] = [
  ["changes", "Merge requests"],
  ["skills", "Skills"],
  ["models", "Models"],
  ["cost", "Waste and cost"],
];

// when is an RFC 3339 time as "2026-10-30 14:02 UTC" (the API sends UTC).
const when = (at: string) => `${at.slice(0, 16).replace("T", " ")} UTC`;

// median is a median of tokens, or a dash when there was no review of that kind.
const median = (m: number | null) => (m === null ? dash : count(Math.round(m)));

// modelText is a model as "provider / model", the name alone when the
// reviews recorded no provider.
const modelText = (m: UsageModelView) => (m.provider === "" ? m.model : `${m.provider} / ${m.model}`);

// mrColumns are the columns of the Merge requests table. Body gives the
// first its cell, the links, which need the platform. A merge request sorts
// by its number.
const mrColumns: UsageColumn<UsageMRView>[] = [
  { key: "number", label: "Merge request", value: (m) => m.iid },
  { key: "models", label: "Models", value: (m) => m.models.map(modelText).join(", "), cell: (m) => <Models models={m.models} />, sortable: false },
  { key: "reviews", label: "Reviews", value: (m) => m.reviews, num: true },
];

// skillColumns are the columns of the Skills table. Only a skill has failed
// runs: the API has no count of them for a model.
const skillColumns: UsageColumn<UsageNamedView>[] = [
  { key: "name", label: "Skill", value: (s) => s.name },
  { key: "runs", label: "Runs", value: (s) => s.runs, num: true },
  { key: "failed", label: "Failed", value: (s) => s.failed, num: true },
];

// modelColumns are the columns of the Models table. One model name can be
// there under two providers; a model with no provider shows a dash.
const modelColumns: UsageColumn<UsageNamedView>[] = [
  { key: "name", label: "Model", value: (m) => m.name },
  { key: "provider", label: "Provider", value: (m) => m.provider, cell: (m) => (m.provider === "" ? dash : m.provider) },
  { key: "runs", label: "Runs", value: (m) => m.runs, num: true },
];

// sortKeys are the keys the tables of this page can sort by; textKeys are
// those of text, which sort A to Z first.
const sortKeys = [...new Set([...usageSortKeys(mrColumns), ...usageSortKeys(skillColumns), ...usageSortKeys(modelColumns)])];
const textKeys = [...new Set([...usageTextKeys(mrColumns), ...usageTextKeys(skillColumns), ...usageTextKeys(modelColumns)])];

const namedKey = (r: UsageNamedView) => `${r.provider}\0${r.name}`;

// UsageRepository is one repository's usage, for admins: the total and the
// token kinds, the tokens per day, then a tab each for its merge requests,
// skills and models, and one for what was wasted and what a review costs.
// The header links to the repository's page and to GitLab or GitHub. The
// period, the kinds, the tab and the table's search, sort and page are in the
// address. Titles, skill and model names are text only.
export default function UsageRepository() {
  const params = useParams();
  const instance = params.instance ?? "";
  const project = params["*"] ?? "";
  const state = useUsageState(VIEWS, sortKeys, textKeys);
  const { period } = state;
  const data = useQuery({
    queryKey: ["usage", instance, project, period],
    queryFn: () => api.get<UsageRepositoryView>(paths.apiRepoUsage(instance, project, period)),
    enabled: project !== "",
  });
  // A repository that is not switched on has no page: the API answers 404.
  if (project === "" || isStatus(data.error, 404)) return <NotFound />;
  return (
    <>
      <nav aria-label="Breadcrumb" className="text-muted-foreground mb-2 text-sm">
        <Link className="text-muted-foreground hover:text-foreground hover:underline" to={paths.usage(state.keep)}>
          Usage
        </Link>{" "}
        / {project}
      </nav>
      <PageHeader
        title={project}
        description={
          <>
            <Link className="text-primary hover:underline" to={paths.repo(instance, project)}>
              Repository page
            </Link>
            {data.isSuccess && <PlatformLink view={data.data} />}
            {` · ${instance} · ${periodText(period)}. Days start at midnight UTC.`}
          </>
        }
        actions={
          <>
            <UsagePeriodSelect period={period} onChange={state.setPeriod} />
            <DownloadLink period={period} instance={instance} project={project} />
          </>
        }
      />
      {data.isPending && <Loading />}
      {data.isError && <ErrorBox error={data.error} />}
      {data.isSuccess && <Body view={data.data} state={state} instance={instance} project={project} />}
    </>
  );
}

// PlatformLink opens the repository on GitLab or GitHub. The address comes
// with the usage; when it is unknown or not http(s), there is no link and
// no dot before it.
function PlatformLink({ view }: { view: UsageRepositoryView }) {
  if (!safeHref(view.webURL)) return null;
  return (
    <>
      {" · "}
      <ExternalLink href={view.webURL} className="text-primary hover:underline">
        Open in {platformName(view.platform)} ↗
      </ExternalLink>
    </>
  );
}

// periodTokens is the tokens of the whole period. The route sends no total
// of its own, and daily holds every day of the period, so the sum of the
// days is the total.
function periodTokens(daily: UsageDayView[]): UsageTokensView {
  const sum: UsageTokensView = { in: 0, out: 0, cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 0, prompt: 0, output: 0, total: 0 };
  for (const d of daily) {
    for (const k of Object.keys(sum) as (keyof UsageTokensView)[]) sum[k] += d.tokens[k];
  }
  return sum;
}

function Body({ view, state, instance, project }: { view: UsageRepositoryView; state: UsageState<View>; instance: string; project: string }) {
  const { kinds } = state;
  const { platform } = view;
  const changes: UsageColumn<UsageMRView>[] = [
    { ...mrColumns[0], cell: (m) => <MRName mr={m} platform={platform} instance={instance} project={project} /> },
    ...mrColumns.slice(1),
  ];
  return (
    <div className="flex flex-col gap-4">
      <UsageTop tokens={periodTokens(view.daily)} reviews={view.reviews} daily={view.daily} kinds={kinds} onToggle={state.toggleKind} onAll={state.allKinds}>
        {/* The server sends the split as sums of all 5 kinds, so it does not follow the filter. */}
        <p className="text-muted-foreground text-sm">{`${sourceText(view.globalTokens, view.teamTokens)} (all token kinds)`}</p>
      </UsageTop>
      <div>
        <Tabs<View> tabs={TABS} value={state.view} onChange={state.setView} />
        <div role="tabpanel">
          {state.view === "changes" && (
            <UsageTable
              key={state.view}
              label="Merge requests"
              rows={view.mergeRequests}
              rowKey={(m) => String(m.iid)}
              columns={changes}
              state={state}
              search={{
                label: "Search merge requests",
                placeholder: "Search number or title",
                text: (m) => `${changeNumber(platform, m.iid)} ${m.title}`,
              }}
              note={view.moreMergeRequests ? "Only the 1,000 merge requests with the most tokens are listed." : undefined}
            />
          )}
          {state.view === "skills" && (
            <UsageTable key={state.view} label="Skills" rows={view.skills} rowKey={namedKey} columns={skillColumns} state={state} />
          )}
          {state.view === "models" && (
            <UsageTable key={state.view} label="Models" rows={view.models} rowKey={namedKey} columns={modelColumns} state={state} />
          )}
          {state.view === "cost" && <WasteAndCost key={state.view} view={view} kinds={kinds} instance={instance} project={project} />}
        </div>
      </div>
    </div>
  );
}

// MRName is a merge request's number and title as one link to its review
// page, the number alone when it has no title. A long title is cut on the
// screen and whole in the hover text. A separate arrow opens the merge
// request on GitLab or GitHub; there is none when its address is not http(s).
function MRName({ mr, platform, instance, project }: { mr: UsageMRView; platform: Platform; instance: string; project: string }) {
  const n = changeNumber(platform, mr.iid);
  return (
    <span className="inline-flex items-center gap-2">
      <Link className="text-primary max-w-md truncate hover:underline" to={paths.review(instance, project, mr.iid)} title={mr.title || undefined}>
        {mr.title === "" ? n : `${n} ${mr.title}`}
      </Link>
      <ExternalLink href={mr.webURL} className="text-muted-foreground hover:text-foreground" label={`Open ${n} in ${platformName(platform)}`}>
        ↗
      </ExternalLink>
    </span>
  );
}

// Models is the models a merge request ran on: the one model, a dash for
// none, or "2 models". Like TokensTotal, that one can be reached with Tab,
// and its title and name list the models.
function Models({ models }: { models: UsageModelView[] }) {
  if (models.length === 0) return dash;
  if (models.length === 1) return modelText(models[0]);
  const names = models.map(modelText).join(", ");
  return (
    <span
      role="group"
      tabIndex={0}
      title={names}
      aria-label={`${models.length} models: ${names}`}
      className="decoration-muted-foreground focus-visible:ring-ring/50 rounded-sm underline decoration-dotted underline-offset-4 outline-none focus-visible:ring-[3px]"
    >
      {models.length} models
    </span>
  );
}

// WasteAndCost is the Wasted table, which follows the kinds that are on, and
// the cost per review. The server sends the medians and the costly reviews
// only as sums of all 5 kinds, so they say "all token kinds".
function WasteAndCost({ view, kinds, instance, project }: { view: UsageRepositoryView; kinds: readonly Kind[]; instance: string; project: string }) {
  const { wasted } = view;
  return (
    <div className="flex flex-col gap-4">
      <UsageCard label="Wasted">
        <Table className={usageTable}>
          <TableHeader className="bg-muted/40">
            <TableRow className="hover:bg-transparent">
              <TableHead>Kind</TableHead>
              <KindHeads kinds={kinds} />
            </TableRow>
          </TableHeader>
          <TableBody>
            <TableRow>
              <TableCell>Failed skills</TableCell>
              <KindCells tokens={wasted.failed} kinds={kinds} />
            </TableRow>
            <TableRow>
              <TableCell>Re-runs someone asked for ({wasted.rerunCount})</TableCell>
              <KindCells tokens={wasted.reruns} kinds={kinds} />
            </TableRow>
          </TableBody>
        </Table>
        <p className="text-muted-foreground border-t px-4 py-3 text-xs">
          A skill that failed in a re-run is in both lines, so they are not added. {reviewsText(wasted.noResult)} without a result and {wasted.superseded} superseded: their tokens are unknown.
        </p>
      </UsageCard>
      <Card role="region" aria-label="Cost per review" className="gap-0 overflow-hidden py-0">
        <CardHeader className="py-3">
          <CardTitle>Cost per review</CardTitle>
          <CardAction>
            <Pill tone="grey">all token kinds</Pill>
          </CardAction>
        </CardHeader>
        <div className="flex items-center gap-3 border-t px-4 py-3 text-sm">
          <div className="grow">Full review median</div>
          <div className={num}>{median(view.fullMedian)}</div>
        </div>
        <div className="flex items-center gap-3 border-t px-4 py-3 text-sm">
          <div className="grow">Incremental review median</div>
          <div className={num}>{median(view.incrementalMedian)}</div>
        </div>
        <CardHeader className="border-t py-3">
          <CardTitle>Reviews over three times their kind's median</CardTitle>
        </CardHeader>
        <div className="border-t">
          {view.outliers.length === 0 ? (
            <EmptyRow>None in this period.</EmptyRow>
          ) : (
            <Table className={usageTable}>
              <TableHeader className="bg-muted/40">
                <TableRow className="hover:bg-transparent">
                  <TableHead>Review</TableHead>
                  <TableHead>Kind</TableHead>
                  <TableHead className={num}>Tokens</TableHead>
                  <TableHead>When</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {view.outliers.map((o) => (
                  <TableRow key={o.runID}>
                    <TableCell>
                      <Link className="text-primary hover:underline" to={paths.review(instance, project, o.iid)}>
                        {changeNumber(view.platform, o.iid)}
                      </Link>
                    </TableCell>
                    <TableCell>{o.incremental ? "Incremental" : "Full"}</TableCell>
                    <TableCell className={num}>{count(o.total)}</TableCell>
                    <TableCell>{when(o.at)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </div>
      </Card>
    </div>
  );
}
