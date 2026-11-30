import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link, Navigate, useSearchParams } from "react-router";

import { TriangleAlert } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { NativeSelect } from "@/components/ui/native-select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import { api, paths, type InstanceAdminView, type RepositoryDetailView, type RepositoryView } from "../api";
import { useMe } from "../layout/me";
import { useWrite } from "../layout/write";
import { SortHeader, compareRows, useTableSort } from "../TableSort";
import { ErrorBox, Loading, PageHeader, Pill, SearchField, Switch, platformName } from "../ui";
import { useSearchText } from "../useSearchText";
import { addRepoHref, canAddRepository } from "./AddRepository";

// The columns the list sorts by, and the ones that start with the biggest first.
const SORT_KEYS = ["name", "reviews", "approved", "failed"] as const;
type SortKey = (typeof SORT_KEYS)[number];
const NUMERIC_KEYS: readonly SortKey[] = ["reviews", "approved", "failed"];

// sortValue is what a row is ordered by under a column.
function sortValue(r: RepositoryView, key: SortKey): string | number {
  if (key === "reviews") return r.last7.reviews;
  if (key === "approved") return r.last7.approved;
  if (key === "failed") return r.last7.failed;
  return r.project;
}

// Repositories lists the repositories pergent reviews, or has paused, that
// the user can see. Admins add them (the Add repository page) and pause and
// resume them (the switch); maintainers of a team add and claim them on an
// instance that lets teams onboard. Remove is on a repository's page.
export default function Repositories() {
  const me = useMe();
  const [params, setParams] = useSearchParams();
  const canAdd = canAddRepository(me);
  const repos = useQuery({ queryKey: ["repositories"], queryFn: () => api.get<RepositoryView[]>("/api/repositories") });
  // An instance being removed can't have a repository resumed: its switch is
  // drawn disabled. Only admins read the instances.
  const instances = useQuery({
    queryKey: ["admin-instances"],
    queryFn: () => api.get<InstanceAdminView[]>("/api/admin/instances"),
    enabled: me.admin,
  });
  const removing = new Set((instances.data ?? []).filter((i) => i.removing).map((i) => i.name));

  const [typed, setTyped, q] = useSearchText();
  const [sort, onSort] = useTableSort<SortKey>(SORT_KEYS, "name", NUMERIC_KEYS);
  const all = useMemo(() => repos.data ?? [], [repos.data]);
  // The teams of the list itself, by name. A ?team= that is not one of them,
  // and not "none", counts as All teams.
  const teams = useMemo(() => {
    const byId = new Map<number, string>();
    for (const r of all) if (r.ownerTeam) byId.set(r.ownerTeam.id, r.ownerTeam.name);
    return [...byId].sort((a, b) => a[1].localeCompare(b[1]));
  }, [all]);
  const teamParam = params.get("team") ?? "";
  const team = teamParam === "none" || teams.some(([id]) => String(id) === teamParam) ? teamParam : "";
  const needle = q.toLowerCase();
  const shown = all
    .filter((r) => needle === "" || r.project.toLowerCase().includes(needle))
    .filter((r) => team === "" || (team === "none" ? r.ownerTeam === null : String(r.ownerTeam?.id) === team))
    .sort((a, b) => compareRows(a, b, (r) => sortValue(r, sort.key), sort.desc, (r) => r.project));
  const filtering = needle !== "" || team !== "";
  // Repositories being reviewed now that no team owns. Paused ones are not counted.
  const noOwner = all.filter((r) => r.ownerTeam === null && r.on).length;
  const setTeam = (value: string) =>
    setParams(
      (old) => {
        const next = new URLSearchParams(old);
        if (value === "") next.delete("team");
        else next.set("team", value);
        return next;
      },
      { replace: true },
    );
  const clearFilters = () => {
    setTyped("");
    setParams(
      (old) => {
        const next = new URLSearchParams(old);
        next.delete("q");
        next.delete("team");
        return next;
      },
      { replace: true },
    );
  };
  // The No owner filter alone: a search text could hide every repository.
  const showNoOwner = new URLSearchParams(params);
  showNoOwner.delete("q");
  showNoOwner.set("team", "none");
  // The picker's old address (?add=1) is the Add repository page now; a team
  // id goes with it.
  if (canAdd && params.get("add") === "1") return <Navigate replace to={addRepoHref(params.get("team") ?? "")} />;
  return (
    <>
      <PageHeader
        title="Repositories"
        description="The repositories pergent reviews that you can see"
        actions={
          canAdd && (
            // A team filter starts the page's owner team.
            <Button asChild size="sm">
              <Link to={addRepoHref(team)}>+ Add repository</Link>
            </Button>
          )
        }
      />
      {me.admin && repos.isSuccess && noOwner > 0 && team !== "none" && (
        <div className="mb-3 flex flex-wrap items-center gap-1.5 text-sm">
          <TriangleAlert className="text-warn size-4" aria-hidden="true" />{" "}
          {noOwner === 1 ? "1 repository has no owner." : `${noOwner} repositories have no owner.`}{" "}
          <Link className="text-primary font-medium hover:underline" replace to={`?${showNoOwner.toString()}`}>
            {noOwner === 1 ? "Show it" : "Show them"}
          </Link>
        </div>
      )}
      {repos.isPending && <Loading />}
      {repos.isError && <ErrorBox error={repos.error} onRetry={() => void repos.refetch()} />}
      {repos.isSuccess &&
        (repos.data.length === 0 ? (
          <Card className="text-muted-foreground px-4 py-8 text-center text-sm">
            No repositories yet.{canAdd && " Use + Add repository to switch one on."}
          </Card>
        ) : (
          <Card className="gap-0 overflow-hidden py-0">
            <div className="flex flex-wrap items-center gap-2 border-b px-4 py-3">
              <SearchField label="Search repositories" value={typed} onChange={setTyped} />
              <NativeSelect className="w-44" aria-label="Team" value={team} onChange={(e) => setTeam(e.target.value)}>
                <option value="">All teams</option>
                <option value="none">No owner</option>
                {teams.map(([id, name]) => (
                  <option key={id} value={String(id)}>
                    {name}
                  </option>
                ))}
              </NativeSelect>
              {filtering && (
                <span className="text-muted-foreground ml-auto text-sm whitespace-nowrap">
                  {shown.length} of {all.length} shown
                </span>
              )}
            </div>
            {shown.length === 0 ? (
              <div className="text-muted-foreground flex flex-wrap items-center justify-center gap-2 px-4 py-8 text-sm">
                No repository matches.{" "}
                <Button type="button" variant="outline" size="sm" onClick={clearFilters}>
                  Clear
                </Button>
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <SortHeader label="Repository" sortKey="name" sort={sort} onSort={onSort} />
                    <TableHead>Owner team</TableHead>
                    <TableHead>Platform</TableHead>
                    {me.admin && <TableHead>Review</TableHead>}
                    <SortHeader label="Reviews (7 days)" sortKey="reviews" sort={sort} onSort={onSort} num />
                    <SortHeader label="Approved" sortKey="approved" sort={sort} onSort={onSort} num />
                    <SortHeader label="Failed" sortKey="failed" sort={sort} onSort={onSort} num />
                    <TableHead>Health</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {shown.map((r) => (
                    <Row key={`${r.instance}/${r.project}`} repo={r} admin={me.admin} removing={removing.has(r.instance)} />
                  ))}
                </TableBody>
              </Table>
            )}
          </Card>
        ))}
    </>
  );
}

function Row({ repo, admin, removing }: { repo: RepositoryView; admin: boolean; removing: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  // The switch pauses and resumes: nothing is lost, so it asks nothing.
  const toggle = useMutation({
    mutationFn: (enabled: boolean) => write<RepositoryDetailView>("PUT", paths.apiAdminRepo(repo.instance, repo.project), { enabled }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["repositories"] }),
  });
  const config = repo.source === "config";
  return (
    <TableRow>
      <TableCell>
        <Link className="mr text-foreground font-medium hover:underline" to={paths.repo(repo.instance, repo.project)}>
          {repo.project}
        </Link>
        {config && (
          <Badge variant="grey" className="ml-2">
            managed by config
          </Badge>
        )}
        {toggle.isError && (
          <div className="mt-2">
            <ErrorBox error={toggle.error} />
          </div>
        )}
      </TableCell>
      <OwnerCell repo={repo} admin={admin} />
      <TableCell>
        <Badge variant="outline" className="text-muted-foreground font-normal">
          {platformName(repo.platform)}
        </Badge>
      </TableCell>
      {admin && (
        <TableCell>
          <Switch
            label={`Review ${repo.project}`}
            checked={toggle.isPending ? (toggle.variables ?? repo.on) : repo.on}
            disabled={config || toggle.isPending || removing}
            onChange={(on) => toggle.mutate(on)}
          />
        </TableCell>
      )}
      <TableCell className="text-right tabular-nums">{repo.last7.reviews}</TableCell>
      <TableCell className="text-right tabular-nums">{repo.last7.approved}</TableCell>
      <TableCell className="text-right tabular-nums">
        {repo.last7.failed > 0 ? (
          <Link
            className="text-primary font-medium hover:underline"
            to={`/reviews?project=${encodeURIComponent(repo.project)}&outcome=failed&days=7`}
            aria-label={`${repo.last7.failed} failed reviews of ${repo.project}`}
          >
            {repo.last7.failed}
          </Link>
        ) : (
          repo.last7.failed
        )}
      </TableCell>
      <TableCell>
        {repo.health === "attention" ? (
          // The problem is on the repository's Setup checks tab.
          <Link to={`${paths.repo(repo.instance, repo.project)}?tab=setup`} aria-label={`Setup checks of ${repo.project}`}>
            <Health health={repo.health} />
          </Link>
        ) : (
          <Health health={repo.health} />
        )}
      </TableCell>
    </TableRow>
  );
}

// ownerCell lets a long team name wrap.
const ownerCell = "max-w-[220px] [overflow-wrap:anywhere] whitespace-normal";

// OwnerCell is the owner team of a repository. A closed team is plain text,
// since its page is not open to the user. No owner is a warning for an admin,
// who can set one on the Teams page, and a quiet "None" for anyone else.
function OwnerCell({ repo, admin }: { repo: RepositoryView; admin: boolean }) {
  const owner = repo.ownerTeam;
  if (owner === null) {
    return (
      <TableCell className={ownerCell}>
        {admin ? (
          <Link
            className="text-warn inline-flex items-center gap-1 font-medium hover:underline"
            to="/admin/teams"
            title="Set the owner with the owner tick on a team's Repositories tab"
          >
            <TriangleAlert className="size-3.5" aria-hidden="true" /> No owner
          </Link>
        ) : (
          <span className="text-muted-foreground">None</span>
        )}
      </TableCell>
    );
  }
  return (
    <TableCell className={ownerCell} title={owner.viaInstance ? `Owns every repository on ${repo.instance}` : undefined}>
      {owner.open ? (
        <Link className="text-primary hover:underline" to={paths.team(owner.id)}>
          {owner.name}
        </Link>
      ) : (
        owner.name
      )}
    </TableCell>
  );
}

function Health({ health }: { health: RepositoryView["health"] }) {
  if (health === "paused") return <Pill tone="grey">Paused</Pill>;
  return health === "ok" ? <Pill tone="ok">OK</Pill> : <Pill tone="warn">Needs attention</Pill>;
}
