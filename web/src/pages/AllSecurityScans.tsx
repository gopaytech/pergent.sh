import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { NativeSelect } from "@/components/ui/native-select";

import { api, paths, query, type RepositoryView, type SecurityScanListView, type SecurityScansFilter, type SecurityState } from "../api";
import { ErrorBox, Loading, PageHeader } from "../ui";
import ScanRows from "./ScanRows";
import { scanStateTone } from "./SecurityScans";

const times: [number, string][] = [
  [7, "Last 7 days"],
  [30, "Last 30 days"],
  [90, "Last 90 days"],
  [365, "Last year"],
];
const defaultDays = 90;

// The scan states, in the order a scan goes through them.
const states: SecurityState[] = ["queued", "running", "complete", "partial", "failed"];

// selectWidth is the width of each select in the filter row: one line on a wide
// screen, the whole width on a phone.
const selectWidth = "sm:w-52";

// AllSecurityScans lists the security scans of every repository the person
// can see, filtered by team, repository, state and time, as the Reviews page
// does; the filters live in the address.
export default function AllSecurityScans() {
  const [params, setParams] = useSearchParams();
  const project = params.get("project") ?? "";
  const stateParam = params.get("state") ?? "";
  const state = states.some((s) => s === stateParam) ? stateParam : "";
  const daysParam = Number(params.get("days"));
  const days = times.some(([d]) => d === daysParam) ? daysParam : defaultDays;
  const repos = useQuery({ queryKey: ["repositories"], queryFn: () => api.get<RepositoryView[]>("/api/repositories") });

  const all = useMemo(() => repos.data ?? [], [repos.data]);
  // The teams that own something in the list, by name. A ?team= that is not
  // one of them, and not "none", counts as All teams.
  const teams = useMemo(() => {
    const byId = new Map<number, string>();
    for (const r of all) if (r.ownerTeam) byId.set(r.ownerTeam.id, r.ownerTeam.name);
    return [...byId].sort((a, b) => a[1].localeCompare(b[1]));
  }, [all]);
  const teamParam = params.get("team") ?? "";
  const team = teamParam === "none" || teams.some(([id]) => String(id) === teamParam) ? teamParam : "";
  const inTeam = (r: RepositoryView, t: string) => t === "" || (t === "none" ? r.ownerTeam === null : String(r.ownerTeam?.id) === t);

  const set = (next: { project?: string; state?: string; days?: number; team?: string }) => {
    const v = { project, state, days, team, ...next };
    // A repository the picked team does not own is dropped with the team change.
    if (next.team !== undefined && !all.some((r) => r.project === v.project && inTeam(r, v.team))) v.project = "";
    setParams(
      new URLSearchParams(
        query([
          ["project", v.project],
          ["state", v.state],
          ["days", v.days === defaultDays ? undefined : v.days],
          ["team", v.team],
        ]).slice(1),
      ),
    );
  };

  const projects = all.filter((r) => inTeam(r, team)).map((r) => r.project);
  if (project && !projects.includes(project)) projects.push(project);

  return (
    <>
      <PageHeader title="Security scans" description="Every security scan of the repositories you can see, newest first" />
      <div className="mb-4 flex flex-wrap items-center gap-2">
        {!repos.isPending && (
          <NativeSelect className={selectWidth} aria-label="Team" value={team} onChange={(e) => set({ team: e.target.value })}>
            <option value="">All teams</option>
            <option value="none">No owner</option>
            {teams.map(([id, name]) => (
              <option key={id} value={String(id)}>
                {name}
              </option>
            ))}
          </NativeSelect>
        )}
        {!repos.isPending && (
          <NativeSelect className={selectWidth} aria-label="Repository" value={project} onChange={(e) => set({ project: e.target.value })}>
            <option value="">All repositories</option>
            {projects.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </NativeSelect>
        )}
        <NativeSelect className={selectWidth} aria-label="State" value={state} onChange={(e) => set({ state: e.target.value })}>
          <option value="">Any state</option>
          {states.map((s) => (
            <option key={s} value={s}>
              {scanStateTone[s][1]}
            </option>
          ))}
        </NativeSelect>
        <NativeSelect className={selectWidth} aria-label="Time" value={days} onChange={(e) => set({ days: Number(e.target.value) })}>
          {times.map(([d, label]) => (
            <option key={d} value={d}>
              {label}
            </option>
          ))}
        </NativeSelect>
      </div>
      {/* A ?team= is checked against the list, so wait for it. */}
      {!(repos.isPending && teamParam) && (
        <ScanList
          filter={{ state: state || undefined, project: project || undefined, days, team: team || undefined }}
          clearTo={project || state || team || days !== defaultDays ? paths.securityScans : undefined}
        />
      )}
    </>
  );
}

// ScanList is a page of scans matching filter, with "Load more" while the API
// has a next page. clearTo, when the list is filtered, is where "Clear the
// filters" goes when nothing matches.
function ScanList({ filter, clearTo }: { filter: SecurityScansFilter; clearTo?: string }) {
  const list = useInfiniteQuery({
    queryKey: ["security-scan-list", filter.state ?? "", filter.project ?? "", filter.days, filter.team ?? ""],
    initialPageParam: "",
    queryFn: ({ pageParam }) => api.get<SecurityScanListView>(paths.apiSecurityScans({ ...filter, cursor: pageParam })),
    getNextPageParam: (last) => last.nextCursor || undefined,
  });
  if (list.isPending) return <Loading />;
  if (list.isError) return <ErrorBox error={list.error} onRetry={() => void list.refetch()} />;
  const items = list.data.pages.flatMap((p) => p.items);
  return (
    // The list has no header, so its first row draws no top line.
    <Card role="region" aria-label="Security scan list" className="gap-0 overflow-hidden py-0 [&>:first-child]:border-t-0">
      {items.length === 0 && clearTo ? (
        <div className="text-muted-foreground px-4 py-6 text-sm">
          No scans match these filters.{" "}
          <Link className="text-primary font-medium hover:underline" to={clearTo}>
            Clear the filters
          </Link>
        </div>
      ) : (
        <ScanRows items={items} empty="No scans match." />
      )}
      {list.hasNextPage && (
        <div className="bg-muted/40 flex justify-end border-t px-4 py-3">
          <Button type="button" variant="outline" size="sm" onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage}>
            Load more
          </Button>
        </div>
      )}
    </Card>
  );
}
