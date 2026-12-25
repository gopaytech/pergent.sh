import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import {
  api,
  paths,
  type UsageClientView,
  type UsageNamedView,
  type UsageOverviewView,
  type UsageRepositoryRowView,
  type UsageTokensView,
} from "../api";
import { ErrorBox, Loading, PageHeader, Pill, Tabs } from "../ui";
import { type Kind, sumKinds } from "../usageKinds";
import { type UsageState, useUsageState } from "../usageState";
import { periodText, UsagePeriodSelect } from "./UsagePeriodSelect";
import { dash, DownloadLink, EmptyRow, num, TestsLine, UsageCard, usageTable } from "./usageParts";
import { KindCells, KindHeads, type UsageColumn, UsageTable, usageSortKeys, usageTextKeys } from "./UsageTable";
import { UsageTop } from "./UsageTop";

type View = "repositories" | "models" | "clients";

const VIEWS: readonly View[] = ["repositories", "models", "clients"];
const TABS: [View, string][] = [
  ["repositories", "Repositories"],
  ["models", "Models"],
  ["clients", "API clients"],
];

const repoName = (r: UsageRepositoryRowView) => `${r.instance}/${r.project}`;

// repoColumns are the columns of the Repositories table. Body gives the name
// its cell, a link that carries the filters on the page.
const repoColumns: UsageColumn<UsageRepositoryRowView>[] = [
  { key: "name", label: "Repository", value: repoName },
  { key: "reviews", label: "Reviews", value: (r) => r.reviews, num: true },
];

// modelColumns are the columns of the Models table. A model with no
// provider shows a dash.
const modelColumns: UsageColumn<UsageNamedView>[] = [
  { key: "name", label: "Model", value: (m) => m.name },
  { key: "provider", label: "Provider", value: (m) => m.provider, cell: (m) => (m.provider === "" ? dash : m.provider) },
  { key: "runs", label: "Runs", value: (m) => m.runs, num: true },
];

// sortKeys are the keys the tables of this page can sort by; textKeys are
// those of text, which sort A to Z first.
const sortKeys = [...new Set([...usageSortKeys(repoColumns), ...usageSortKeys(modelColumns)])];
const textKeys = [...new Set([...usageTextKeys(repoColumns), ...usageTextKeys(modelColumns)])];

// Usage is where the model tokens went across every repository and API client,
// for admins: the total and the token kinds, the tokens per day, then a tab
// each for the repositories, the models and the API clients. The period, the
// kinds, the tab and the table's search, sort and page are in the address.
// The numbers are text only.
export default function Usage() {
  const state = useUsageState(VIEWS, sortKeys, textKeys);
  const { period } = state;
  const data = useQuery({
    queryKey: ["usage", period],
    queryFn: () => api.get<UsageOverviewView>(paths.apiUsage(period)),
  });
  return (
    <>
      <PageHeader
        title="Usage"
        description={`Where the model tokens went: ${periodText(period)}. Days start at midnight UTC.`}
        actions={
          <>
            <UsagePeriodSelect period={period} onChange={state.setPeriod} />
            <DownloadLink period={period} />
          </>
        }
      />
      {data.isPending && <Loading />}
      {data.isError && <ErrorBox error={data.error} />}
      {data.isSuccess && <Body view={data.data} state={state} />}
    </>
  );
}

function Body({ view, state }: { view: UsageOverviewView; state: UsageState<View> }) {
  const { kinds } = state;
  const columns: UsageColumn<UsageRepositoryRowView>[] = [{ ...repoColumns[0], cell: (r) => <RepoName row={r} state={state} /> }, repoColumns[1]];
  return (
    <div className="flex flex-col gap-4">
      <UsageTop tokens={view.tokens} reviews={view.reviews} daily={view.daily} kinds={kinds} onToggle={state.toggleKind} onAll={state.allKinds}>
        <TestsLine tests={view.tests} kinds={kinds} />
      </UsageTop>
      <div>
        <Tabs<View> tabs={TABS} value={state.view} onChange={state.setView} />
        <div role="tabpanel">
          {state.view === "repositories" && (
            <UsageTable
              key={state.view}
              label="Repositories"
              rows={view.repositories}
              rowKey={repoName}
              columns={columns}
              state={state}
              search={{ label: "Search repositories", placeholder: "Search repositories", text: repoName }}
              empty="No repository used tokens in this period."
            />
          )}
          {state.view === "models" && (
            <UsageTable key={state.view} label="Models" rows={view.models} rowKey={(m) => `${m.provider}\0${m.name}`} columns={modelColumns} state={state} />
          )}
          {state.view === "clients" && <Clients key={state.view} clients={view.clients} kinds={kinds} />}
        </div>
      </div>
    </div>
  );
}

// RepoName is a repository's name. An active or paused repository links to
// its usage page with the period and the kinds; a removed one has no page
// (the API answers 404), so it keeps a link to its own CSV.
function RepoName({ row, state }: { row: UsageRepositoryRowView; state: UsageState<View> }) {
  if (row.switchedOn || row.paused) {
    return (
      <span className="inline-flex items-center gap-2">
        <Link className="text-primary hover:underline" to={paths.usageRepo(row.instance, row.project, state.keep)}>
          {repoName(row)}
        </Link>
        {row.paused && <Pill tone="grey">paused</Pill>}
      </span>
    );
  }
  return (
    <span className="inline-flex items-center gap-2">
      {repoName(row)}
      <Pill tone="grey">removed</Pill>
      <DownloadLink period={state.period} instance={row.instance} project={row.project} inline />
    </span>
  );
}

// byKinds orders rows by the tokens of the kinds that are on, biggest first;
// equal rows keep the server's order.
function byKinds<T extends { tokens: UsageTokensView }>(rows: readonly T[], kinds: readonly Kind[]): T[] {
  return [...rows].sort((a, b) => sumKinds(b.tokens, kinds) - sumKinds(a.tokens, kinds));
}

// Clients is the API clients table: each client, then its tenants under it.
// It has no search and no sort buttons: the biggest sum of the kinds that
// are on comes first, for the clients and for the tenants of each.
function Clients({ clients, kinds }: { clients: UsageClientView[]; kinds: readonly Kind[] }) {
  return (
    <UsageCard label="API clients">
      {clients.length === 0 ? (
        <EmptyRow>No usage in this period.</EmptyRow>
      ) : (
        <Table className={usageTable}>
          <TableHeader className="bg-muted/40">
            <TableRow className="hover:bg-transparent">
              <TableHead>Client and tenants</TableHead>
              <TableHead className={num}>Reviews</TableHead>
              <KindHeads kinds={kinds} />
            </TableRow>
          </TableHeader>
          <TableBody>
            {byKinds(clients, kinds).map((c) => (
              <ClientRows key={c.name} client={c} kinds={kinds} />
            ))}
          </TableBody>
        </Table>
      )}
    </UsageCard>
  );
}

// ClientRows is a client's row and one row for each of its tenants under it.
// A tenant is whatever the caller sent: it is shown as text, "" as no tenant.
function ClientRows({ client, kinds }: { client: UsageClientView; kinds: readonly Kind[] }) {
  // The name, Reviews, each kind that is on and Total.
  const columns = 2 + kinds.length + 1;
  return (
    <>
      <TableRow>
        <TableCell>
          <Link className="text-primary hover:underline" to={paths.clientPage(client.name)}>
            {client.name}
          </Link>
        </TableCell>
        <TableCell className={num}>{client.reviews}</TableCell>
        <KindCells tokens={client.tokens} kinds={kinds} />
      </TableRow>
      {/* A tenant is muted and set in under its client. */}
      {byKinds(client.tenants, kinds).map((t) => (
        <TableRow key={t.tenant} className="text-muted-foreground">
          <TableCell>
            <span className="pl-4">{t.tenant === "" ? "(no tenant)" : t.tenant}</span>
          </TableCell>
          <TableCell className={num}>{t.reviews}</TableCell>
          <KindCells tokens={t.tokens} kinds={kinds} />
        </TableRow>
      ))}
      {client.moreTenants > 0 && (
        <TableRow className="text-muted-foreground">
          <TableCell colSpan={columns}>
            <span className="pl-4">{`and ${client.moreTenants} more ${client.moreTenants === 1 ? "tenant" : "tenants"}`}</span>
          </TableCell>
        </TableRow>
      )}
    </>
  );
}
