import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState, type FormEvent, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";

import { SearchIcon, TriangleAlert } from "lucide-react";

import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect } from "@/components/ui/native-select";

import {
  ApiError,
  api,
  paths,
  type AvailableView,
  type InstanceAdminView,
  type LibrarySkill,
  type Me,
  type MyTeamView,
  type RepositoryDetailView,
  type SwitchOnBody,
  type TeamView,
} from "../api";
import { useMe } from "../layout/me";
import { useWrite } from "../layout/write";
import { ErrorBox, Loading, NotFound, PageHeader } from "../ui";
import { countText } from "../Fold";
import { ReviewSetup, noSetup, setupFields, setupText, type Setup } from "./ReviewSetup";
import { StepCard } from "./StepCard";

// canAddRepository says whether the session may use the Add repository page:
// an admin, or a maintainer on an instance that lets teams onboard.
export const canAddRepository = (me: Me) => me.admin || me.onboardInstances.length > 0;

// addRepoHref is the address of the Add repository page. A team id starts
// its owner team; anything else (the list's "none" filter) is left out.
export const addRepoHref = (team: string | number = "") => (/^\d+$/.test(String(team)) ? `/repos/add?team=${team}` : "/repos/add");

// AddRepository is the Add repository page (/repos/add): the picker, in 3
// numbered cards, under a link back to Repositories. The person stays here
// after Switch on, Claim or Resume, so they can add several repositories in
// a row. Anyone who may not add one finds nothing here.
export default function AddRepository() {
  const me = useMe();
  if (!canAddRepository(me)) return <NotFound />;
  return (
    <>
      <Link className="text-muted-foreground mb-3 inline-block text-sm hover:underline" to="/repos">
        ← Repositories
      </Link>
      <PageHeader
        title="Add repository"
        description="Choose where it lives, who owns it and what the review checks, then switch it on."
      />
      <Picker />
    </>
  );
}

// field is one labelled field of the picker: the label 6px above its control.
const field = "grid min-w-0 content-start gap-1.5";

// hint is a muted line under a field.
const hint = "text-muted-foreground text-xs";

// pickerRow is one repository of the picker, or a line in its place.
const pickerRow = "flex items-center gap-4 border-b px-5 py-3.5 text-sm last:border-b-0";

// searchWait is how long the search waits after the last key press before
// it reads the list again.
export const searchWait = 300;

function InstanceSelect({ instance, names, onChange }: { instance: string; names: string[]; onChange: (name: string) => void }) {
  return (
    <div className={field}>
      <Label htmlFor="picker-instance">Instance</Label>
      <NativeSelect id="picker-instance" value={instance} onChange={(e) => onChange(e.target.value)}>
        <option value="">Choose an instance</option>
        {names.map((n) => (
          <option key={n} value={n}>
            {n}
          </option>
        ))}
      </NativeSelect>
    </div>
  );
}

// InstanceChoice is the admin's: every instance not being removed.
function InstanceChoice({ instance, onChange }: { instance: string; onChange: (name: string) => void }) {
  const instances = useQuery({
    queryKey: ["admin-instances"],
    queryFn: () => api.get<InstanceAdminView[]>("/api/admin/instances"),
  });
  if (instances.isPending) return <Loading />;
  if (instances.isError) return <ErrorBox error={instances.error} />;
  // One being removed has nothing to switch on.
  const choices = instances.data.filter((i) => !i.removing);
  if (choices.length === 0) return <div className="text-muted-foreground text-sm">No instance yet. Add one under Integrations.</div>;
  return <InstanceSelect instance={instance} names={choices.map((i) => i.name)} onChange={onChange} />;
}

// OwnerText is the Owner team field when there is nothing to choose: its
// name, as text, and what it means.
function OwnerText({ children }: { children: ReactNode }) {
  return (
    <div className={field}>
      <span className="text-sm leading-none font-medium">Owner team</span>
      <div className="flex min-h-9 items-center text-sm">{children}</div>
      <div className={hint}>Its maintainers can tune and pause it.</div>
    </div>
  );
}

// projectParts splits a path into its group, with " / " between the parts
// ("" for none), and its name.
export function projectParts(project: string): { group: string; name: string } {
  const parts = project.split("/");
  const name = parts.pop() ?? project;
  return { group: parts.join(" / "), name };
}

// stateTone is the badge tone of a repository's state.
const stateTone = { on: "ok", paused: "warn", off: "grey" } as const;
const stateWord = { on: "On", paused: "Paused", off: "Off" } as const;

// ActKind is what a row's button does.
type ActKind = "onboard" | "claim" | "resume";

// Done is what happened to a row on this page: the kind, the setup a Switch
// on sent (setupText: "defaults" for none, "" for Claim and Resume), and the
// repository page, with the path as the server spells it.
type Done = { kind: ActKind; setup: string; open: string };

// Picker lists the repositories the review bot or App of an instance can
// reach, to switch one on. The person names the instance first. An admin
// switches repositories on; a maintainer onboards, claims or resumes the ones
// of a team they maintain (the buttons follow the row's state and owner). A
// row that was switched on, claimed or resumed here says so, with a link to
// the repository, in place of its button. The review setup, like the owner
// team, applies to every Switch on from the page. The steps are 3 cards:
// where and who, the review setup, and the list.
function Picker() {
  const me = useMe();
  const [instance, setInstance] = useState("");
  // The rows done on this page, by instance/project, so a result that comes
  // back after the instance changed is never shown under the new one.
  const [done, setDone] = useState(() => new Map<string, Done>());
  // A new instance also drops the last button's error.
  const pick = (name: string) => {
    setInstance(name);
    setDone(new Map());
    act.reset();
  };
  const choice = me.admin ? (
    <InstanceChoice instance={instance} onChange={pick} />
  ) : (
    <InstanceSelect instance={instance} names={me.onboardInstances} onChange={pick} />
  );
  const write = useWrite();
  const client = useQueryClient();
  // The search is sent a moment after typing stops, or at once on Enter.
  const [text, setText] = useState("");
  const [search, setSearch] = useState("");
  useEffect(() => {
    const t = text.trim();
    if (t === search) return;
    const timer = setTimeout(() => setSearch(t), searchWait);
    return () => clearTimeout(timer);
  }, [text, search]);
  // The list shows the repositories that are off, or all of them. It filters
  // the rows read; the pages read stay the same.
  const [show, setShow] = useState<"off" | "all">("off");
  // ?team=<id> (from a team's + Add repository) pre-selects the owner team.
  const [params] = useSearchParams();
  // Only a team id starts the owner; the list filter value "none" does not.
  const [ownerTeam, setOwnerTeam] = useState(/^\d+$/.test(params.get("team") ?? "") ? (params.get("team") ?? "") : "");
  const chosen = instance !== "";
  // The owner team is optional. A list that can't be read leaves the select out.
  const teams = useQuery({ queryKey: ["teams"], queryFn: () => api.get<TeamView[]>("/api/teams"), enabled: me.admin });
  // A maintainer owns through the teams they maintain.
  const myTeams = useQuery({ queryKey: ["my-teams"], queryFn: () => api.get<MyTeamView[]>("/api/me/teams"), enabled: !me.admin });
  const maintained = (myTeams.data ?? []).filter((t) => t.role === "maintainer");
  const today = chosen ? teams.data?.find((t) => t.repos.some((r) => r.instance === instance && r.project === "" && r.owner)) : undefined;
  // A repository switched on here gets the default skills unless the review
  // setup chooses some: with none set, it has no skills and isn't reviewed.
  // A library that can't be read says nothing.
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  const noDefaults = library.isSuccess && !library.data.some((s) => s.inDefaults);
  // The review setup every Switch on sends; the defaults send nothing.
  const [setup, setSetup] = useState<Setup>(noSetup);
  // Choose with nothing ticked is a list the server refuses: Switch on waits
  // for a tick.
  const emptyChoice = setup.skills?.length === 0 || setup.ruleSets?.length === 0;
  const base = me.admin
    ? `/api/admin/instances/${encodeURIComponent(instance)}/repositories`
    : `/api/repositories/available?instance=${encodeURIComponent(instance)}`;
  const sep = me.admin ? "?" : "&";
  // The list comes 50 at a time; Load more reads the next page. Pages stay
  // while one is refetched, so a window focus doesn't read them all again.
  const available = useInfiniteQuery({
    queryKey: ["available", instance, search],
    queryFn: ({ pageParam }) =>
      api.get<AvailableView>(`${base}${sep}search=${encodeURIComponent(search)}${pageParam > 1 ? `&page=${pageParam}` : ""}`),
    initialPageParam: 1,
    getNextPageParam: (last) => (last.hasMore ? last.page + 1 : undefined),
    staleTime: 0,
    refetchOnWindowFocus: false,
    enabled: chosen,
  });
  // A repository that came on two pages (the list moved between requests)
  // shows once.
  const items = useMemo(() => {
    const seen = new Set<string>();
    const out: AvailableView["items"] = [];
    for (const r of (available.data?.pages ?? []).flatMap((p) => p.items)) {
      const key = `${r.instance}/${r.project}`;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(r);
    }
    return out;
  }, [available.data]);
  const truncated = available.data?.pages.some((p) => p.truncated) ?? false;
  // instanceOwner is the team that owns the whole instance ("" for none): a
  // maintainer's choice of team is made for them, as the owner team.
  const instanceOwner = me.admin ? "" : (available.data?.pages[0]?.instanceOwner ?? "");
  const mine = new Set(maintained.map((t) => t.name));
  // The team a maintainer acts for: the instance's owner, their only team,
  // or the one they chose. An admin's is the select's, "" for none.
  const team = me.admin
    ? ownerTeam
    : instanceOwner !== ""
      ? String(maintained.find((t) => t.name === instanceOwner)?.id ?? "")
      : maintained.length === 1
        ? String(maintained[0].id)
        : maintained.some((t) => String(t.id) === ownerTeam)
          ? ownerTeam
          : "";
  const act = useMutation({
    // inst and sent are the instance and the review setup on the page when
    // the button was pressed. Claim and Resume send no setup: they keep the
    // repository's own.
    mutationFn: ({ kind, instance: inst, project, setup: sent }: { kind: ActKind; instance: string; project: string; setup: Setup }) => {
      if (kind === "claim") return write<RepositoryDetailView>("POST", paths.apiRepoClaim(inst, project), { team: Number(team) });
      if (kind === "resume") return write<RepositoryDetailView>("PUT", paths.apiAdminRepo(inst, project), { enabled: true });
      const body: SwitchOnBody = {
        project,
        instance: inst,
        ...(team !== "" && { ownerTeam: Number(team) }),
        ...setupFields(sent),
      };
      return write<RepositoryDetailView>("POST", "/api/repositories", body);
    },
    // The page stays: the row says what happened and links to the
    // repository, under the path the server returned.
    onSuccess: (detail, { kind, instance: inst, project, setup: sent }) => {
      client.invalidateQueries({ queryKey: ["repositories"] });
      client.invalidateQueries({ queryKey: ["available"] });
      client.invalidateQueries({ queryKey: ["my-teams"] });
      client.invalidateQueries({ queryKey: ["teams"] });
      if (team !== "") client.invalidateQueries({ queryKey: ["team", Number(team)] });
      const open = paths.repo(detail.repo.instance, detail.repo.project);
      setDone((old) => new Map(old).set(`${inst}/${project}`, { kind, setup: kind === "onboard" ? setupText(sent) : "", open }));
    },
  });
  // The state badge of a row: its state and owner team, such as
  // "On · Payments" or "Paused · no owner".
  const badge = (r: AvailableView["items"][number]) => (
    <Badge variant={stateTone[r.state]} className="font-normal">
      {stateWord[r.state]} · {r.ownerTeam === "" ? "no owner" : r.ownerTeam}
      {!me.admin && r.ownerTeam !== "" && mine.has(r.ownerTeam) ? " (your team)" : ""}
    </Badge>
  );
  // The right side of a row: its button, its state badge, or both.
  const rowAction = (r: AvailableView["items"][number]) => {
    const d = done.get(`${instance}/${r.project}`);
    if (d) {
      const what = d.kind === "onboard" ? `Switched on · ${d.setup}` : d.kind === "claim" ? "Claimed" : "Resumed";
      return (
        <span className="text-muted-foreground text-xs">
          {what} ·{" "}
          <Link className="text-primary font-medium hover:underline" to={d.open} aria-label={`Open ${r.project}`}>
            Open
          </Link>
        </span>
      );
    }
    const button = (kind: ActKind, label: string, needsTeam: boolean) => (
      <Button
        type="button"
        variant="outline"
        size="sm"
        aria-label={`${label} ${r.project}`}
        disabled={act.isPending || (needsTeam && team === "") || (kind === "onboard" && emptyChoice)}
        onClick={() => act.mutate({ kind, instance, project: r.project, setup })}
      >
        {label}
      </Button>
    );
    if (me.admin) {
      if (r.state === "off") return button("onboard", "Switch on", false);
      if (r.state === "paused")
        return (
          <>
            {badge(r)}
            {button("resume", "Resume", false)}
          </>
        );
      return badge(r);
    }
    const owned = r.ownerTeam !== "";
    if (owned && !mine.has(r.ownerTeam)) return badge(r);
    if (r.state === "off") return button("onboard", "Onboard", true);
    if (!owned) {
      const claim = r.config ? <span className="text-muted-foreground text-xs">managed by the config file</span> : button("claim", "Claim", true);
      return (
        <>
          {badge(r)}
          {claim}
        </>
      );
    }
    if (r.state === "on") return badge(r);
    return (
      <>
        {badge(r)}
        {button("resume", "Resume", false)}
      </>
    );
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setSearch(text.trim());
  };
  // The rows shown: with Off only, the ones off, and any done on this page,
  // so a row switched on here keeps its line after the list is read again.
  const shown = items.filter((r) => show === "all" || r.state === "off" || done.has(`${instance}/${r.project}`));
  const off = items.filter((r) => r.state === "off").length;
  // What the count covers: the whole list, the search's, or the pages read
  // so far when there are more. The API gives no total.
  const counted = available.hasNextPage ? "loaded so far" : search !== "" ? "match the search" : "the review bot can reach";
  const lastEmpty = available.hasNextPage && available.data?.pages.at(-1)?.items.length === 0;
  // ownerField is the Owner team field of step 1, beside the instance.
  const ownerField = me.admin ? (
    teams.isSuccess && (
      <div className={field}>
        <Label htmlFor="picker-owner-team">Owner team</Label>
        <NativeSelect
          id="picker-owner-team"
          aria-describedby="picker-owner-team-hint"
          value={ownerTeam}
          onChange={(e) => setOwnerTeam(e.target.value)}
        >
          <option value="">None</option>
          {teams.data.map((t) => (
            <option key={t.id} value={t.id}>
              {t.name}
            </option>
          ))}
        </NativeSelect>
        <div id="picker-owner-team-hint" className={hint}>
          Its maintainers can tune and pause it.
        </div>
        {today && (
          <div className={hint}>
            Owner today: {today.name} (all repositories of {instance})
          </div>
        )}
      </div>
    )
  ) : !chosen ? (
    <OwnerText>
      <span className="text-muted-foreground">Choose an instance first.</span>
    </OwnerText>
  ) : instanceOwner !== "" ? (
    <OwnerText>
      {instanceOwner} (all repositories of {instance})
    </OwnerText>
  ) : myTeams.isSuccess && maintained.length > 1 ? (
    <div className={field}>
      <Label htmlFor="picker-owner-team">Owner team</Label>
      <NativeSelect
        id="picker-owner-team"
        aria-describedby="picker-owner-team-hint"
        value={ownerTeam}
        onChange={(e) => setOwnerTeam(e.target.value)}
      >
        <option value="">Choose a team</option>
        {maintained.map((t) => (
          <option key={t.id} value={t.id}>
            {t.name}
          </option>
        ))}
      </NativeSelect>
      <div id="picker-owner-team-hint" className={hint}>
        Its maintainers can tune and pause it.
      </div>
    </div>
  ) : maintained.length === 1 ? (
    <OwnerText>{maintained[0].name}</OwnerText>
  ) : null;
  return (
    <section aria-label="Add repository" className="mb-4 grid gap-4">
      {/* Ticked skills replace the default list, so the warning goes away. */}
      {noDefaults && !setup.skills?.length && (
        <Alert variant="warn" className="items-center gap-3 py-2.5 has-[>svg]:flex [&>svg]:translate-y-0" role="note">
          <TriangleAlert className="size-4 shrink-0" aria-hidden="true" />
          <span className="min-w-0 grow">No default skills are set. A repository with no skills is not reviewed.</span>
          <Button asChild variant="outline" size="sm" className="text-foreground">
            <Link to="/admin/settings">Set default skills</Link>
          </Button>
        </Alert>
      )}
      <StepCard step={1} title="Where and who">
        <div className="grid gap-4 px-5 sm:grid-cols-2">
          {choice}
          {ownerField}
        </div>
      </StepCard>
      {chosen && (
        <ReviewSetup value={setup} onChange={setSetup} builtInRulesOff={available.data?.pages[0]?.builtInRulesOff ?? ""} />
      )}
      {chosen && (
        <StepCard step={3} title="Pick repositories" className="gap-0 overflow-hidden pb-0">
          <form className="grid gap-4 px-5 pt-4 sm:grid-cols-[minmax(0,1fr)_12rem]" onSubmit={submit}>
            <div className={field}>
              <Label htmlFor="picker-search">Search</Label>
              <span className="relative">
                <SearchIcon
                  className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2"
                  aria-hidden="true"
                />
                <Input
                  id="picker-search"
                  className="pl-8"
                  type="search"
                  placeholder="Search by path"
                  maxLength={100}
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                />
              </span>
            </div>
            <div className={field}>
              <Label htmlFor="picker-show">Show</Label>
              <NativeSelect id="picker-show" value={show} onChange={(e) => setShow(e.target.value === "all" ? "all" : "off")}>
                <option value="off">Off only</option>
                <option value="all">All</option>
              </NativeSelect>
            </div>
          </form>
          <div className="text-muted-foreground px-5 pt-3 pb-4 text-[13px]" aria-live="polite">
            {available.data
              ? `${countText(items.length, "repository", "repositories")} ${counted} · ${off} off`
              : available.isPending
                ? "Reading the list…"
                : ""}
          </div>
          {act.isError && (
            <div className="px-5 pb-4">
              {act.error instanceof ApiError && act.error.status === 404 && act.variables?.kind === "onboard" ? (
                <Alert variant="destructive" className="block">
                  The review bot can't reach this repository now. It may have been renamed or moved. Reload the list.
                </Alert>
              ) : (
                <ErrorBox error={act.error} />
              )}
            </div>
          )}
          {available.isError && !available.isFetchNextPageError && (
            <div className="px-5 pb-4">
              <ErrorBox error={available.error} />
            </div>
          )}
          {available.data && (
            <div className="border-t">
              {truncated && (
                <div className="text-muted-foreground border-b px-5 py-2.5 text-[13px]">The list is too long to read whole. Search to find others.</div>
              )}
              {items.length === 0 && !available.hasNextPage && (
                <div className={`${pickerRow} text-muted-foreground`}>No repository to switch on.</div>
              )}
              {items.length > 0 && shown.length === 0 && !lastEmpty && (
                <div className={`${pickerRow} text-muted-foreground`}>
                  {available.hasNextPage
                    ? "Everything loaded so far is on or paused. Load more, or show all."
                    : "Every repository here is on or paused. Show all to see them."}
                </div>
              )}
              {shown.length > 0 && (
                <ul aria-label="Repositories">
                  {shown.map((r) => {
                    const { group, name } = projectParts(r.project);
                    return (
                      <li className={pickerRow} key={`${r.instance}/${r.project}`} title={r.project}>
                        <div className="min-w-0 grow">
                          <span className="sr-only">{r.project}</span>
                          {group !== "" && (
                            <div className="text-muted-foreground truncate text-xs" aria-hidden="true">
                              {group}
                            </div>
                          )}
                          <div className="truncate text-[15px] font-medium" aria-hidden="true">
                            {name}
                          </div>
                        </div>
                        <div className="flex shrink-0 flex-wrap items-center justify-end gap-2">{rowAction(r)}</div>
                      </li>
                    );
                  })}
                </ul>
              )}
              {lastEmpty && <div className={`${pickerRow} text-muted-foreground`}>Everything on this page is already switched on.</div>}
              {available.hasNextPage && (
                <div className="bg-muted/40 flex justify-end border-t px-5 py-3">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={available.isFetchingNextPage}
                    onClick={() => available.fetchNextPage()}
                  >
                    Load more
                  </Button>
                </div>
              )}
              {available.isFetchNextPageError && (
                <div className="px-5 py-3">
                  <ErrorBox error={available.error} />
                </div>
              )}
            </div>
          )}
          {!available.data && <div className="pb-5" />}
        </StepCard>
      )}
    </section>
  );
}
