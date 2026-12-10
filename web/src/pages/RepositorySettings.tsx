import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";

import { TriangleAlert } from "lucide-react";

import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect } from "@/components/ui/native-select";
import { cn } from "@/lib/utils";

import {
  api,
  paths,
  skillBudget,
  type BuiltInRule,
  type CIJobNamesView,
  type CIJobs,
  type DetectedSkill,
  type InputsView,
  type LibrarySkill,
  type RuleSet,
  type LinkableView,
  type Link as RepoLink,
  type RepoSettings,
  type OwnerTeamView,
  type RepoTeamsView,
  type TeamSkillOption,
  type RepositoryDetailView,
  type SettingsUpdate,
  type TrustedAuthor,
  type TrustMode,
} from "../api";
import BuiltInRulePicker from "../BuiltInRulePicker";
import CIJobsEditor, { tidyCIJobs } from "../CIJobsEditor";
import CommentLayoutEditor from "../CommentLayoutEditor";
import { FoldCard, countText, openFoldOf } from "../Fold";
import LinkedReposEditor, { tidyLinks, type LinkableState } from "../LinkedReposEditor";
import { useWrite } from "../layout/write";
import { isTeamSkill, teamSkillPrefix, teamSkillsWarning } from "../skillScope";
import { parseQuota, quotaProblem, quotaText } from "../quota";
import RuleSetPicker from "../RuleSetPicker";
import SaveBar from "../SaveBar";
import SourceBadge from "../SourceBadge";
import { blockingHelp, blockingLabel, failureHelp, failureLabel, notUsedNote } from "../statusSettings";
import { ErrorBox, Loading, Switch, bytesText } from "../ui";
import { useUnsavedGuard } from "../unsaved";
import RepoModelChain from "./RepoModelChain";
import SecurityScanCard from "../SecurityScanCard";
import ScanLimits from "./SecurityScanSettings";

// SettingsTab edits a repository's settings (maintainers and admins only;
// the page hides the tab from others). A config-managed repository's are
// shown disabled. queryKey is the page's own: the address may spell the
// project differently from the server.
export default function SettingsTab({ view, queryKey }: { view: RepositoryDetailView; queryKey: unknown[] }) {
  const client = useQueryClient();
  const write = useWrite();
  const { repo } = view;
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  // The rule library, to choose and order rule sets from; the page doesn't
  // wait for it.
  const ruleLibrary = useQuery({ queryKey: ["rule-sets"], queryFn: () => api.get<RuleSet[]>("/api/rule-sets") });
  // pergent's built-in rules, to choose from; the page doesn't wait for them.
  const builtIns = useQuery({ queryKey: ["built-in-rules"], queryFn: () => api.get<BuiltInRule[]>("/api/built-in-rules") });
  // The skills found in the repository's folders, from the default branch:
  // the same read the Skills & instructions tab shows.
  const inputs = useQuery({
    queryKey: ["inputs", repo.instance, repo.project],
    queryFn: () => api.get<InputsView>(paths.apiRepoInputs(repo.instance, repo.project)),
  });
  const [note, setNote] = useState("");
  // The form's draft differs from what is saved: leaving asks first, and a
  // new answer from the server (a refetch, another tab's save) waits until
  // the draft is saved or dropped instead of wiping it.
  const [dirty, setDirty] = useState(false);
  useUnsavedGuard(dirty);
  const settingsKey = JSON.stringify(view.settings);
  const [formKey, setFormKey] = useState(settingsKey);
  useEffect(() => {
    if (!dirty) setFormKey(settingsKey);
  }, [settingsKey, dirty]);
  // Linked repositories are an admin's, on a GitHub repository the dashboard
  // sets up: only then is the list of repositories to link asked for.
  const canSetLinks = view.role === "admin";
  const [search, setSearch] = useState("");
  const linkable = useQuery({
    queryKey: ["linkable", repo.instance, repo.project, search],
    queryFn: () => api.get<LinkableView>(paths.apiLinkable(repo.instance, repo.project, search)),
    enabled: canSetLinks && repo.platform === "github" && repo.source !== "config",
    placeholderData: keepPreviousData,
  });

  // The job names the platform shows in the repository's recent runs, to
  // suggest in the CI jobs card. Not asked for a repository the config sets up
  // (nothing there is edited). A failed read gives no names and no warning.
  const ciNames = useQuery({
    queryKey: ["ci-job-names", repo.instance, repo.project],
    queryFn: () => api.get<CIJobNamesView>(paths.apiRepoCIJobNames(repo.instance, repo.project)),
    enabled: repo.source !== "config",
    retry: false,
  });

  const done = (detail: RepositoryDetailView, message: string) => {
    client.setQueryData(queryKey, detail);
    // Saved: the form starts again from the answer.
    setDirty(false);
    setFormKey(JSON.stringify(detail.settings));
    client.invalidateQueries({ queryKey: ["repositories"] });
    // The server dropped its kept read of the repository's skills.
    client.invalidateQueries({ queryKey: ["inputs", repo.instance, repo.project] });
    // What can be linked depends on the links now.
    client.invalidateQueries({ queryKey: ["linkable", repo.instance, repo.project] });
    setNote(message);
  };
  const save = useMutation({
    mutationFn: (body: SettingsUpdate) =>
      write<RepositoryDetailView>("PUT", paths.apiRepoSettings(repo.instance, repo.project), body),
    onMutate: () => setNote(""),
    onSuccess: (d) => done(d, "Saved."),
  });
  const reset = useMutation({
    mutationFn: () => write<RepositoryDetailView>("POST", paths.apiRepoReset(repo.instance, repo.project), {}),
    onMutate: () => setNote(""),
    onSuccess: (d) => done(d, "Every setting is back to the global value."),
  });

  if (library.isPending) return <Loading />;
  if (library.isError) return <ErrorBox error={library.error} />;
  const locked = repo.source === "config";
  const busy = save.isPending || reset.isPending;
  return (
    <>
      <Form
        // A new answer from the server starts the form again from it, once
        // nothing is left unsaved (see formKey).
        key={formKey}
        settings={view.settings}
        library={library.data}
        ruleLibrary={ruleLibrary.isSuccess ? ruleLibrary.data : null}
        builtIns={builtIns.isSuccess ? builtIns.data : builtIns.isError ? "error" : "loading"}
        builtInsOff={view.builtInRulesOff}
        detected={
          inputs.isPending
            ? { status: "loading" }
            : inputs.isError
              ? { status: "error", error: inputs.error }
              : { status: "ok", items: inputs.data.detected }
        }
        attention={view.attention.map((a) => a.message)}
        locked={locked}
        teamSkills={view.teamSkills}
        canSetTeamSkills={view.canSetTeamSkills}
        noOwner={view.ownerTeam === null}
        // Only an admin of the repository changes its re-run caps.
        canSetCaps={view.role === "admin"}
        canSetLinks={canSetLinks}
        // Who is trusted is an admin's to say too.
        canSetTrust={view.role === "admin"}
        // So is the token quota.
        canSetQuota={view.role === "admin"}
        // And the two status settings.
        canSetStatus={view.role === "admin"}
        instanceTrust={view.instanceTrustedAuthorsOnly}
        platform={repo.platform}
        ciNames={ciNames.isSuccess ? ciNames.data.names : null}
        linkable={
          linkable.isError
            ? { status: "error", error: linkable.error }
            : linkable.data !== undefined
              ? { status: "ok", view: linkable.data }
              : // Not asked for (the config sets the repository up): nothing to pick from.
                linkable.fetchStatus === "idle"
                ? { status: "ok", view: { items: [], truncated: false } }
                : { status: "loading" }
        }
        onSearch={setSearch}
        busy={busy}
        onDirty={setDirty}
        onSave={(body) => save.mutate(body)}
        onReset={() => {
          // Only an admin's reset covers the re-run caps.
          const caps =
            view.role === "admin"
              ? ""
              : " The re-run caps stay as they are; only an admin of this repository resets them. So do the linked repositories, who is trusted, the token quota and the status settings.";
          if (window.confirm(`Put every setting of this repository back to the global value?${caps} The review models and the security scan models stay as they are.`)) reset.mutate();
        }}
      />
      {note && (
        <div className="text-ok mb-4 text-sm" role="status">
          {note}
        </div>
      )}
      {save.isError && (
        <div className="mb-4">
          <ErrorBox error={save.error} />
        </div>
      )}
      {reset.isError && (
        <div className="mb-4">
          <ErrorBox error={reset.error} />
        </div>
      )}
      {/* The model chain is not a setting: it has its own routes, and the
          config does not set it, so it is there for every repository. */}
      <RepoModelChain instance={repo.instance} project={repo.project} ownerTeam={view.ownerTeam !== null} defaultOpen={false} />
      <SecurityScanCard
        path={paths.apiRepoSecurityChain(repo.instance, repo.project)}
        resetPath={paths.apiRepoSecurityChainReset(repo.instance, repo.project)}
        queryKey={["security-chain", repo.instance, repo.project]}
        invalidate={[["security-chain", repo.instance, repo.project], ["security", repo.instance, repo.project], ["team-security-chain"], ["admin-security-chain"]]}
        paused={repo.paused}
        after={<ScanLimits instance={repo.instance} project={repo.project} paused={repo.paused} />}
        afterClear={
          view.ownerTeam !== null
            ? "Scans then use the team's security scan models, or the global ones, or the review models."
            : "Scans then use the global security scan models, or the review models."
        }
      />
      {/* Which teams cover a repository is an admin's to say, also for a
          repository the config sets up: it is not one of its settings. */}
      {view.role === "admin" && (
        <RepoTeams
          instance={repo.instance}
          project={repo.project}
          ownerTeam={view.ownerTeam}
          teamSkillsNote={teamSkillsWarning(view.settings.skills.value, view.ownerTeam?.name)}
        />
      )}
      {/* Last, so nothing else on the tab sits under it. Pausing is the
          switch on Repositories; the config removes its own repositories. */}
      {view.actions.remove && <RemoveRepository instance={repo.instance} project={repo.project} coveringTeams={view.coveringTeams} teamSkillsNote={teamSkillsWarning(view.settings.skills.value, view.ownerTeam?.name)} />}
    </>
  );
}

// RemoveRepository deletes a repository from pergent for good, after a
// confirm, and goes back to the list.
function RemoveRepository({
  instance,
  project,
  coveringTeams,
  teamSkillsNote,
}: {
  instance: string;
  project: string;
  coveringTeams: string[];
  teamSkillsNote: string;
}) {
  const client = useQueryClient();
  const write = useWrite();
  const navigate = useNavigate();
  const remove = useMutation({
    mutationFn: () => write<RepositoryDetailView>("DELETE", paths.apiRepo(instance, project)),
    onSuccess: () => {
      client.invalidateQueries({ queryKey: ["repositories"] });
      navigate("/repos");
    },
  });
  const ask = () => {
    if (
      window.confirm(
        `Remove ${project} from pergent? Its settings and team links are deleted, and its webhook and clone credentials are removed.${coveringTeams.length > 0 ? ` These teams also lose it: ${coveringTeams.join(", ")}.` : ""} This can't be undone.${teamSkillsNote}`,
      )
    )
      remove.mutate();
  };
  return (
    <FoldCard label="Remove repository" title="Remove repository" summary="delete it from pergent for good">
      <div className="grid justify-items-start gap-3 px-4 py-3">
        <div className="text-muted-foreground text-sm">
          Its settings and team links are deleted, and its webhook and clone credentials are removed. This cannot be undone.
        </div>
        {remove.isError && <ErrorBox error={remove.error} />}
        <Button type="button" variant="destructive" size="sm" disabled={remove.isPending} onClick={ask}>
          Remove repository
        </Button>
      </div>
    </FoldCard>
  );
}

// RepoTeams is, for an admin, the teams that list this repository: the same
// data as the Teams page, seen from the repository. A team that covers the
// whole instance is shown as such and left alone here.
function RepoTeams({
  instance,
  project,
  ownerTeam,
  teamSkillsNote,
}: {
  instance: string;
  project: string;
  ownerTeam: OwnerTeamView | null;
  teamSkillsNote: string;
}) {
  const key = ["repo-teams", instance, project];
  // Kept here: a saved answer starts the form again, which would lose it.
  const [saved, setSaved] = useState(false);
  const teams = useQuery({ queryKey: key, queryFn: () => api.get<RepoTeamsView>(paths.apiRepoTeams(instance, project)) });
  return (
    <FoldCard
      label="Teams"
      title="Teams"
      summary={teams.isSuccess ? teamsSummary(teams.data) : undefined}
    >
      {teams.isPending && <Loading />}
      {teams.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={teams.error} />
        </div>
      )}
      {teams.isSuccess &&
        (teams.data.teams.length === 0 ? (
          <div className={muted}>
            No team yet. Create one on{" "}
            <Link className="text-primary hover:underline" to="/admin/teams">
              Teams
            </Link>
            .
          </div>
        ) : (
          // A new answer from the server starts the list again from it.
          <RepoTeamsForm
            key={JSON.stringify(teams.data)}
            data={teams.data}
            instance={instance}
            project={project}
            ownerTeam={ownerTeam}
            teamSkillsNote={teamSkillsNote}
            queryKey={key}
            saved={saved}
            setSaved={setSaved}
          />
        ))}
    </FoldCard>
  );
}

function RepoTeamsForm({
  data,
  instance,
  project,
  ownerTeam,
  teamSkillsNote,
  queryKey,
  saved,
  setSaved,
}: {
  data: RepoTeamsView;
  instance: string;
  project: string;
  ownerTeam: OwnerTeamView | null;
  teamSkillsNote: string;
  queryKey: unknown[];
  saved: boolean;
  setSaved: (saved: boolean) => void;
}) {
  const client = useQueryClient();
  const write = useWrite();
  const [ticked, setTicked] = useState(() => new Set(data.teams.filter((t) => t.direct).map((t) => t.id)));
  const save = useMutation({
    mutationFn: (ids: number[]) => write<RepoTeamsView>("PUT", paths.apiRepoTeams(instance, project), { teams: ids }),
    onMutate: () => setSaved(false),
    onSuccess: (d) => {
      client.setQueryData(queryKey, d);
      // The Teams page and the Users page's team column read the same rows.
      client.invalidateQueries({ queryKey: ["teams"] });
      client.invalidateQueries({ queryKey: ["users"] });
      // Dropping the owning team changes the owner the list, the repository
      // page and the Reviews team filter show.
      client.invalidateQueries({ queryKey: ["repositories"] });
      client.invalidateQueries({ queryKey: ["repo", instance, project] });
      client.invalidateQueries({ queryKey: ["my-teams"] });
      setSaved(true);
    },
  });
  const toggle = (id: number, on: boolean) => {
    const next = new Set(ticked);
    if (on) next.add(id);
    else next.delete(id);
    setTicked(next);
    setSaved(false);
  };
  return (
    <form
      className="grid gap-3 px-4 py-3"
      onSubmit={(e) => {
        e.preventDefault();
        // Unticking the owner team ends its ownership (unless it owns the whole
        // instance): its skills then fail the reviews that name them.
        const clearsOwner =
          ownerTeam !== null &&
          !ownerTeam.viaInstance &&
          data.teams.some((t) => t.id === ownerTeam.id && t.direct) &&
          !ticked.has(ownerTeam.id);
        if (clearsOwner && teamSkillsNote !== "" && !window.confirm(`${ownerTeam.name} stops owning ${project}.${teamSkillsNote}`)) return;
        save.mutate([...ticked].sort((a, b) => a - b));
      }}
    >
      {data.teams.map((t) => (
        <Label className="leading-snug font-normal" key={t.id}>
          <input
            type="checkbox"
            className="accent-primary size-4 shrink-0"
            checked={ticked.has(t.id)}
            onChange={(e) => toggle(t.id, e.target.checked)}
          />
          <span>
            {t.name} <span className="text-muted-foreground text-xs">{t.members === 1 ? "1 member" : `${t.members} members`}</span>
            {t.wholeInstance && <span className="text-muted-foreground text-xs"> · covers every repository of {instance}</span>}
          </span>
        </Label>
      ))}
      <div className="text-muted-foreground text-sm">
        A team covers the repositories it lists, or all of an instance. Edit a team's members on Teams.
      </div>
      {save.isError && <ErrorBox error={save.error} />}
      {saved && (
        <div className="text-ok text-sm" role="status">
          Saved.
        </div>
      )}
      <div>
        <Button type="submit" size="sm" disabled={save.isPending}>
          Save teams
        </Button>
      </div>
    </form>
  );
}

// The one-line summaries of the folded cards, read from the draft, so a
// folded card still says what it holds, edits included.
const reviewsSummary = (d: Draft) =>
  `${d.approve ? "approves clean reviews" : "never approves"} · blocking issues: ${d.blockingStatus === "neutral" ? "neutral" : "failed"}`;

const ciSummary = (c: CIJobs) => {
  const n = c.jobs.filter((j) => j.name.trim() !== "").length;
  return n === 0 ? "none chosen" : `${countText(n, "job")}${c.wait ? `, waits up to ${c.wait}` : ""}`;
};

const linksSummary = (d: Draft) =>
  d.linkedReposEnabled ? countText(d.linkedRepos.length, "linked repository", "linked repositories") : "off";

const jobSummary = (d: Draft) =>
  [d.jobTimeoutSeconds.trim() && `timeout ${d.jobTimeoutSeconds.trim()}s`, d.maxTurns.trim() && `${d.maxTurns.trim()} steps`, d.jobMemory.trim() && `memory ${d.jobMemory.trim()}`]
    .filter(Boolean)
    .join(" · ");

// teamsSummary names the teams that cover the repository, itself or its
// whole instance.
const teamsSummary = (v: RepoTeamsView) => {
  const on = v.teams.filter((t) => t.direct || t.wholeInstance).map((t) => t.name);
  return on.length === 0 ? "no team" : on.join(", ");
};

type Draft = {
  approve: boolean;
  reviewDrafts: boolean;
  inlineFindings: boolean;
  commandsAuthorAndMaintainersOnly: boolean;
  incrementalReviews: boolean;
  learnFromDismissals: boolean;
  quietReviews: boolean;
  checkDeleted: boolean;
  // The CI jobs as typed (the editor keeps blanks while someone types).
  ciJobs: CIJobs;
  // Admins only: the impact check across linked repositories, and the links
  // (blank lines in the watched paths are kept while typing).
  linkedReposEnabled: boolean;
  linkedRepos: RepoLink[];
  // null is the default layout.
  commentLayout: string[] | null;
  failureStatus: string;
  blockingStatus: string;
  // mode "default" is a null skills setting: the default list.
  skillsMode: "default" | "choose";
  skills: string[];
  repoSkills: string[];
  // mode "default" is a null ruleSets setting: the default list.
  ruleSetsMode: "default" | "choose";
  ruleSets: string[];
  // The built-in rules chosen, by name; [] is none.
  builtInRules: string[];
  jobTimeoutSeconds: string;
  maxTurns: string;
  jobMemory: string;
  rerunLimitPerMR: string;
  rerunLimitPerRepo: string;
  // "" follows the instance.
  trustedAuthorsOnly: "" | "on" | "off";
  trustedAuthors: TrustedAuthor[];
  // The quota as typed; "" is none of its own.
  monthlyTokenQuota: string;
};

// trustModeWords is a trusted-authors mode in words.
const trustModeWords = (m: TrustMode) => (m === "follow_visibility" ? "follow visibility" : m);

const stepsProblem = "Max steps is a whole number from 5 to 200.";
const capProblem = "The re-run caps are whole numbers from 1 to 1000.";

// capBody is the value to send for a re-run cap field that changed: a whole
// number from 1 to 1000, or null (empty: the default); undefined when the
// text is neither.
function capBody(text: string): number | null | undefined {
  const t = text.trim();
  if (t === "") return null;
  if (!/^\d+$/.test(t)) return undefined;
  const n = Number(t);
  return n >= 1 && n <= 1000 ? n : undefined;
}

// sameLayout is whether two layouts are the same list in the same order, or
// both the default (null).
function sameLayout(a: string[] | null, b: string[] | null) {
  return a === null || b === null ? a === b : a.length === b.length && a.every((x, i) => x === b[i]);
}

function sameSet(a: string[], b: string[]) {
  return a.length === b.length && a.every((x) => b.includes(x));
}

// DetectedState is what the read of the repository's skill folders came to:
// still loading, an error, or the skills found.
type DetectedState = { status: "loading" } | { status: "error"; error: unknown } | { status: "ok"; items: DetectedSkill[] };

function Form({
  settings,
  library: librarySkills,
  ruleLibrary,
  builtIns,
  builtInsOff,
  detected,
  attention,
  locked,
  teamSkills,
  canSetTeamSkills,
  noOwner,
  canSetCaps,
  canSetLinks,
  canSetTrust,
  canSetQuota,
  canSetStatus,
  instanceTrust,
  platform,
  ciNames,
  linkable,
  onSearch,
  busy,
  onDirty,
  onSave,
  onReset,
}: {
  settings: RepoSettings;
  library: LibrarySkill[];
  // ruleLibrary is the rule library; null while it is read (or can't be).
  ruleLibrary: RuleSet[] | null;
  // builtIns are pergent's built-in rules, or where their read is.
  // builtInsOff is why reviews would leave chosen ones out.
  builtIns: BuiltInRule[] | "loading" | "error";
  builtInsOff: string;
  detected: DetectedState;
  attention: string[];
  locked: boolean;
  // The owner team's skills a team: entry may name, and whether the session
  // may change those entries.
  teamSkills: TeamSkillOption[];
  canSetTeamSkills: boolean;
  // noOwner: the repository has no owner team. Its team: entries can't
  // resolve, so anyone who may edit the settings may remove them (never add).
  noOwner: boolean;
  canSetCaps: boolean;
  canSetLinks: boolean;
  canSetTrust: boolean;
  canSetQuota: boolean;
  canSetStatus: boolean;
  // instanceTrust is the instance's mode, which "Instance default" follows.
  instanceTrust: TrustMode;
  platform: string;
  // ciNames are the job names seen in the last runs; null when not read.
  ciNames: string[] | null;
  linkable: LinkableState;
  onSearch: (text: string) => void;
  busy: boolean;
  // onDirty hears whether the draft differs from what is saved.
  onDirty: (dirty: boolean) => void;
  onSave: (body: SettingsUpdate) => void;
  onReset: () => void;
}) {
  const library = librarySkills.map((s) => s.name);
  // The owner team's skills are named team:<name>; their size counts too.
  const teamNames = teamSkills.map((s) => teamSkillPrefix + s.name);
  const sizeOf = new Map([...librarySkills.map((s) => [s.name, s.size] as const), ...teamSkills.map((s) => [teamSkillPrefix + s.name, s.size] as const)]);
  // The default list, in the library's order.
  const defaultSkills = librarySkills.filter((s) => s.inDefaults).map((s) => s.name);
  // skills null is the default list.
  const skillsNow = settings.skills.value ?? defaultSkills;
  // The default rule sets, by name.
  const defaultRuleSets = (ruleLibrary ?? []).filter((x) => x.inDefaults).map((x) => x.name);
  const initial: Draft = {
    approve: settings.approve.value,
    reviewDrafts: settings.reviewDrafts.value,
    inlineFindings: settings.inlineFindings.value,
    commandsAuthorAndMaintainersOnly: settings.commandsAuthorAndMaintainersOnly.value,
    incrementalReviews: settings.incrementalReviews.value,
    learnFromDismissals: settings.learnFromDismissals.value,
    quietReviews: settings.quietReviews.value,
    checkDeleted: settings.checkDeleted.value,
    ciJobs: tidyCIJobs(settings.ciJobs.value),
    linkedReposEnabled: settings.linkedReposEnabled.value,
    linkedRepos: settings.linkedRepos.value.map((l) => ({ ...l, watched: [...l.watched] })),
    commentLayout: settings.commentLayout.overridden ? settings.commentLayout.value : null,
    failureStatus: settings.failureStatus.value,
    blockingStatus: settings.blockingStatus.value,
    skillsMode: settings.skills.value === null ? "default" : "choose",
    skills: skillsNow,
    repoSkills: settings.repoSkills.value,
    ruleSetsMode: (settings.ruleSets?.value ?? null) === null ? "default" : "choose",
    ruleSets: settings.ruleSets?.value ?? [],
    builtInRules: settings.builtInRules?.value ?? [],
    jobTimeoutSeconds: String(settings.jobTimeoutSeconds.value),
    maxTurns: String(settings.maxTurns.value),
    jobMemory: settings.jobMemory.value,
    rerunLimitPerMR: String(settings.rerunLimitPerMR.value),
    rerunLimitPerRepo: String(settings.rerunLimitPerRepo.value),
    trustedAuthorsOnly:
      settings.trustedAuthorsOnly.overridden && settings.trustedAuthorsOnly.value !== "follow_visibility" ? settings.trustedAuthorsOnly.value : "",
    trustedAuthors: settings.trustedAuthors.value,
    monthlyTokenQuota: quotaText(settings.monthlyTokenQuota?.value ?? null),
  };
  const [newAuthor, setNewAuthor] = useState("");
  const [d, setD] = useState<Draft>(initial);
  const [problem, setProblem] = useState("");
  // A change clears the last refusal: it was about the draft before it.
  const set = <K extends keyof Draft>(k: K, v: Draft[K]) => {
    setProblem("");
    setD((old) => ({ ...old, [k]: v }));
  };
  const dirty = !locked && JSON.stringify(d) !== JSON.stringify(initial);
  useEffect(() => onDirty(dirty), [dirty, onDirty]);
  // refuse says why the draft can't be saved, and takes the person to the
  // field it is about: the save bar is far from most of them.
  const refuse = (text: string, field?: string) => {
    setProblem(text);
    if (!field) return;
    const el = document.querySelector<HTMLElement>(`[aria-label="${field}"]`);
    const show = () => {
      el?.scrollIntoView?.({ block: "center" });
      el?.focus();
    };
    // A field in a folded card is hidden: open the card, then show the field
    // once it is drawn.
    if (openFoldOf(el)) setTimeout(show, 0);
    else show();
  };
  // Skills the repository names that the library, or the owner team, no
  // longer has: shown, and dropped by a save of the skills when the session
  // may remove them.
  const gone = skillsNow.filter((s) => !library.includes(s) && !teamNames.includes(s));
  const goneGlobal = gone.filter((s) => !isTeamSkill(s));
  const goneTeam = gone.filter(isTeamSkill);
  const skillNames = [...library, ...teamNames, ...gone];
  const disabled = locked || busy;
  // What the review would take of library text, the default list or the choice.
  const used = d.skillsMode === "default" ? defaultSkills : d.skills;
  // Who may remove team: entries: an admin or a maintainer of the owner team,
  // and, with no owner team, anyone who may edit the settings.
  const mayRemoveTeam = canSetTeamSkills || noOwner;
  // The stored list holds team: entries this session can't remove: going back
  // to the global skills would drop them (null), which the server refuses.
  const holdsTeamSkills = !mayRemoveTeam && initial.skillsMode === "choose" && initial.skills.some(isTeamSkill);
  const total = used.reduce((sum, name) => sum + (sizeOf.get(name) ?? 0), 0);

  // The detected skills that can be turned on, then the names turned on that
  // the folders no longer hold; each name once, in the order the folders list.
  const found = detected.status === "ok" ? detected.items : [];
  const foundNames = [...new Set(found.map((x) => x.name))];
  const missing = initial.repoSkills.filter((n) => !foundNames.includes(n));
  const repoOrder = [...foundNames, ...missing];

  const submit = () => {
    const body: SettingsUpdate = {};
    if (d.approve !== initial.approve) body.approve = d.approve;
    if (d.reviewDrafts !== initial.reviewDrafts) body.reviewDrafts = d.reviewDrafts;
    if (d.inlineFindings !== initial.inlineFindings) body.inlineFindings = d.inlineFindings;
    if (d.commandsAuthorAndMaintainersOnly !== initial.commandsAuthorAndMaintainersOnly) {
      body.commandsAuthorAndMaintainersOnly = d.commandsAuthorAndMaintainersOnly;
    }
    if (d.incrementalReviews !== initial.incrementalReviews) body.incrementalReviews = d.incrementalReviews;
    if (d.learnFromDismissals !== initial.learnFromDismissals) body.learnFromDismissals = d.learnFromDismissals;
    if (d.quietReviews !== initial.quietReviews) body.quietReviews = d.quietReviews;
    if (d.checkDeleted !== initial.checkDeleted) body.checkDeleted = d.checkDeleted;
    // No jobs clears the setting, as null does.
    const ci = tidyCIJobs(d.ciJobs);
    if (JSON.stringify(ci) !== JSON.stringify(initial.ciJobs)) {
      if (ci.jobs.length > 0) body.ciJobs = ci;
      else if (initial.ciJobs.jobs.length > 0) body.ciJobs = null;
    }
    // Who is trusted is an admin's: a maintainer's save never carries it
    // (the server would refuse the whole save).
    if (canSetTrust) {
      if (d.trustedAuthorsOnly !== initial.trustedAuthorsOnly) body.trustedAuthorsOnly = d.trustedAuthorsOnly === "" ? null : d.trustedAuthorsOnly;
      if (JSON.stringify(d.trustedAuthors) !== JSON.stringify(initial.trustedAuthors)) {
        body.trustedAuthors = d.trustedAuthors.length === 0 ? null : d.trustedAuthors;
      }
    }
    // The token quota is an admin's too: it stops the repository's reviews.
    if (canSetQuota && settings.monthlyTokenQuota && d.monthlyTokenQuota.trim() !== initial.monthlyTokenQuota) {
      const quota = parseQuota(d.monthlyTokenQuota);
      if (quota === undefined) {
        refuse(quotaProblem, "Monthly token quota");
        return;
      }
      if (quota !== settings.monthlyTokenQuota.value) body.monthlyTokenQuota = quota;
    }
    // The linked repositories are an admin's: a maintainer's save never
    // carries them (the server would refuse the whole save). No links is sent
    // as null.
    if (canSetLinks && platform === "github") {
      if (d.linkedReposEnabled !== initial.linkedReposEnabled) body.linkedReposEnabled = d.linkedReposEnabled;
      const links = tidyLinks(d.linkedRepos);
      if (JSON.stringify(links) !== JSON.stringify(tidyLinks(initial.linkedRepos))) {
        body.linkedRepos = links.length === 0 ? null : links;
      }
    }
    // A repository that follows the default and ends up with the list it
    // already shows (a row moved and moved back) has changed nothing: sending
    // it would pin the repository to today's default.
    const followed = initial.commentLayout === null && d.commentLayout !== null && sameLayout(d.commentLayout, settings.commentLayout.value);
    if (!followed && !sameLayout(d.commentLayout, initial.commentLayout)) body.commentLayout = d.commentLayout;
    // The status settings are an admin's: a maintainer's save never carries
    // them (the server would refuse the whole save).
    if (canSetStatus) {
      if (d.failureStatus !== initial.failureStatus) body.failureStatus = d.failureStatus;
      if (d.blockingStatus !== initial.blockingStatus) body.blockingStatus = d.blockingStatus;
    }
    if (d.skillsMode === "default" && !holdsTeamSkills) {
      // Back to the default list: null resets the setting.
      if (initial.skillsMode === "choose") body.skills = null;
    } else if (initial.skillsMode === "default" || holdsTeamSkills || !sameSet(d.skills, initial.skills)) {
      // Choosing names the list, even when it holds what the default list does.
      // The team: entries stay as stored unless the session may remove them;
      // then those no longer in the owner team's skills are dropped.
      const teamKept = mayRemoveTeam ? teamNames.filter((s) => d.skills.includes(s)) : initial.skills.filter(isTeamSkill);
      const kept = [...library.filter((s) => d.skills.includes(s)), ...teamKept];
      if (kept.length === 0) {
        refuse("Keep at least one library skill on.");
        return;
      }
      body.skills = kept;
    }
    // None is sent as null, which resets the setting.
    if (!sameSet(d.builtInRules, initial.builtInRules)) body.builtInRules = d.builtInRules.length === 0 ? null : d.builtInRules;
    if (d.ruleSetsMode === "default") {
      // Back to the default list: null resets the setting.
      if (initial.ruleSetsMode === "choose") body.ruleSets = null;
    } else if (initial.ruleSetsMode === "default" || d.ruleSets.join() !== initial.ruleSets.join()) {
      // The order matters: the first entry that matches a file wins.
      const kept = ruleLibrary === null ? d.ruleSets : d.ruleSets.filter((n) => ruleLibrary.some((x) => x.name === n));
      if (kept.length === 0) {
        refuse("Choose at least one rule set, or use the global rule sets.");
        return;
      }
      body.ruleSets = kept;
    }
    // The detected skills are only sent when they were read: without the
    // read the page doesn't know what the switches would say.
    if (detected.status === "ok" && !sameSet(d.repoSkills, initial.repoSkills)) {
      body.repoSkills = repoOrder.filter((n) => d.repoSkills.includes(n));
    }
    if (d.jobTimeoutSeconds.trim() !== initial.jobTimeoutSeconds) {
      const t = d.jobTimeoutSeconds.trim();
      if (t !== "" && (!/^\d+$/.test(t) || Number(t) < 60 || Number(t) > 7200)) {
        refuse("The timeout is a whole number of seconds, from 60 to 7200.", "Timeout (seconds)");
        return;
      }
      body.jobTimeoutSeconds = t === "" ? null : Number(t);
    }
    if (d.maxTurns.trim() !== initial.maxTurns) {
      const t = d.maxTurns.trim();
      if (t !== "" && (!/^\d+$/.test(t) || Number(t) < 5 || Number(t) > 200)) {
        refuse(stepsProblem, "Max steps");
        return;
      }
      body.maxTurns = t === "" ? null : Number(t);
    }
    if (d.jobMemory.trim() !== initial.jobMemory) {
      body.jobMemory = d.jobMemory.trim() === "" ? null : d.jobMemory.trim();
    }
    // The caps are an admin's: a maintainer's save never carries them (the
    // server would refuse the whole save).
    if (canSetCaps) {
      for (const key of ["rerunLimitPerMR", "rerunLimitPerRepo"] as const) {
        if (d[key].trim() === initial[key]) continue;
        const v = capBody(d[key]);
        if (v === undefined) {
          refuse(capProblem, key === "rerunLimitPerMR" ? "Re-run cap per MR/PR (per day)" : "Re-run cap per repository (per day)");
          return;
        }
        body[key] = v;
      }
    }
    if (Object.keys(body).length === 0) {
      refuse("Nothing changed.");
      return;
    }
    setProblem("");
    onSave(body);
  };

  return (
    <Locked.Provider value={locked}>
      <FoldCard
        label="Reviews"
        title="Reviews"
        summary={reviewsSummary(d)}
        defaultOpen
      >
        {attention.map((m) => (
          // No role: a setup check is not news, as an error is.
          <Alert variant="warn" role={undefined} className="flex gap-2.5 rounded-none border-x-0 border-t-0" key={m}>
            <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
            <span className="prose">{m}</span>
          </Alert>
        ))}
        <Setting
          name="Approve clean reviews"
          overridden={settings.approve.overridden}
          help="When off, pergent still reviews and comments but never approves."
        >
          <Switch label="Approve clean reviews" checked={d.approve} disabled={disabled} onChange={(v) => set("approve", v)} />
        </Setting>
        <Setting
          name={blockingLabel}
          overridden={settings.blockingStatus.overridden}
          help={blockingHelp}
        >
          <NativeSelect
            aria-label={blockingLabel}
            value={d.blockingStatus}
            disabled={disabled || !canSetStatus}
            onChange={(e) => set("blockingStatus", e.target.value)}
          >
            <option value="failed">failed (blocks merge)</option>
            <option value="neutral">neutral</option>
          </NativeSelect>
          {!locked && !canSetStatus && <div className="text-muted-foreground text-xs">Only an admin changes this.</div>}
        </Setting>
        <Setting name={failureLabel} overridden={settings.failureStatus.overridden} help={failureHelp}>
          <NativeSelect
            aria-label={failureLabel}
            value={d.failureStatus}
            disabled={disabled || !canSetStatus}
            onChange={(e) => set("failureStatus", e.target.value)}
          >
            <option value="failed">failed (blocks merge)</option>
            <option value="neutral">neutral</option>
          </NativeSelect>
          {d.blockingStatus === "neutral" && <div className="text-muted-foreground text-xs">{notUsedNote}</div>}
          {!locked && !canSetStatus && <div className="text-muted-foreground text-xs">Only an admin changes this.</div>}
        </Setting>
        <Setting
          name="Review drafts"
          overridden={settings.reviewDrafts.overridden}
          help="When off, a draft isn't reviewed until it is marked ready."
        >
          <Switch label="Review drafts" checked={d.reviewDrafts} disabled={disabled} onChange={(v) => set("reviewDrafts", v)} />
        </Setting>
        <Setting
          name="Inline findings"
          overridden={settings.inlineFindings.overridden}
          help="Post each finding as a comment on its lines, with a one-click fix when it is small. Off keeps every finding in the review comment."
        >
          <Switch
            label="Inline findings"
            checked={d.inlineFindings}
            disabled={disabled}
            onChange={(v) => set("inlineFindings", v)}
          />
        </Setting>
        <Setting
          name="Only the author and maintainers use commands"
          overridden={settings.commandsAuthorAndMaintainersOnly.overridden}
          help="When on, only the author of a change and the repository's maintainers and owners can use pergent commands on it. When off, anyone with write access can."
        >
          <Switch
            label="Only the author and maintainers use commands"
            checked={d.commandsAuthorAndMaintainersOnly}
            disabled={disabled}
            onChange={(v) => set("commandsAuthorAndMaintainersOnly", v)}
          />
        </Setting>
        <Setting
          name="Trusted authors only"
          overridden={settings.trustedAuthorsOnly.overridden}
          help="When on, a change from an author without write access and not on the list below isn't reviewed until someone with write access starts it. The instance's default follows the repository's visibility: on for a public repository."
        >
          <NativeSelect
            aria-label="Trusted authors only"
            value={d.trustedAuthorsOnly}
            disabled={disabled || !canSetTrust}
            onChange={(e) => set("trustedAuthorsOnly", e.target.value as Draft["trustedAuthorsOnly"])}
          >
            <option value="">
              Instance default ({trustModeWords(instanceTrust)})
            </option>
            <option value="on">on</option>
            <option value="off">off</option>
          </NativeSelect>
        </Setting>
        {canSetQuota && settings.monthlyTokenQuota && (
          <Setting
            name="Monthly token quota"
            overridden={settings.monthlyTokenQuota.overridden}
            help="Tokens per calendar month (UTC): input, cache read, cache write, output and reasoning. Empty: only the instance's quota applies."
          >
            <Input
              type="text"
              inputMode="numeric"
              aria-label="Monthly token quota"
              placeholder="no quota"
              value={d.monthlyTokenQuota}
              disabled={disabled}
              onChange={(e) => set("monthlyTokenQuota", e.target.value)}
            />
          </Setting>
        )}
        <div className={setRow} role="group" aria-label="Trusted authors">
          <div>
            <div className={setName}>
              Trusted authors <SetBadge overridden={settings.trustedAuthors.overridden} />
            </div>
            <div className={setHelp}>
              People without write access whose changes are reviewed without anyone starting them, such as a regular outside
              contributor or a bot. A username is looked up when you save, and kept by the platform's user ID.
            </div>
            {d.trustedAuthors.length === 0 && <div className="text-muted-foreground mt-2 text-sm">Nobody.</div>}
            {d.trustedAuthors.map((a) => (
              <div className="flex items-center gap-3 border-b py-2 text-sm last:border-b-0" key={`${a.id ?? "new"}/${a.username}`}>
                <span className="min-w-0 grow font-mono text-xs">{a.username}</span>
                {!disabled && canSetTrust && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    aria-label={`Remove ${a.username}`}
                    onClick={() =>
                      set(
                        "trustedAuthors",
                        d.trustedAuthors.filter((x) => x !== a),
                      )
                    }
                  >
                    Remove
                  </Button>
                )}
              </div>
            ))}
            {!locked && !canSetTrust && (
              <div className="text-muted-foreground mt-2 text-xs">Only admins of this repository change who is trusted.</div>
            )}
          </div>
          {!disabled && canSetTrust && (
            <div className="flex items-center gap-2">
              <Input
                aria-label="Add a username"
                placeholder="username"
                maxLength={255}
                value={newAuthor}
                onChange={(e) => setNewAuthor(e.target.value)}
              />
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  const name = newAuthor.trim();
                  if (name !== "" && !d.trustedAuthors.some((a) => a.username.toLowerCase() === name.toLowerCase())) {
                    set("trustedAuthors", [...d.trustedAuthors, { username: name }]);
                  }
                  setNewAuthor("");
                }}
              >
                Add
              </Button>
            </div>
          )}
        </div>
        <Setting
          name="Incremental reviews"
          overridden={settings.incrementalReviews.overridden}
          help="After a push, review only the files changed since the last review."
        >
          <Switch
            label="Incremental reviews"
            checked={d.incrementalReviews}
            disabled={disabled}
            onChange={(v) => set("incrementalReviews", v)}
          />
        </Setting>
        <Setting
          name="Learn from dismissals"
          overridden={settings.learnFromDismissals.overridden}
          help="Later reviews are told what people with write access rejected, and why."
        >
          <Switch
            label="Learn from dismissals"
            checked={d.learnFromDismissals}
            disabled={disabled}
            onChange={(v) => set("learnFromDismissals", v)}
          />
        </Setting>
        <Setting
          name="Quiet reviews"
          overridden={settings.quietReviews.overridden}
          help="Fewer nitpicks, no suggestion threads and a shorter comment. Blocking findings, failures and approval stay the same."
        >
          <Switch
            label="Quiet reviews"
            checked={d.quietReviews}
            disabled={disabled}
            onChange={(v) => set("quietReviews", v)}
          />
        </Setting>
        <Setting
          name="Review deleted and renamed files"
          overridden={settings.checkDeleted.overridden}
          help="Reviews the lines a change deletes, and checks what still uses deleted files and renamed files' old paths. Costs more tokens. Needs pergent v0.10.0 or newer; an older image ignores it."
        >
          <Switch
            label="Review deleted and renamed files"
            checked={d.checkDeleted}
            disabled={disabled}
            onChange={(v) => set("checkDeleted", v)}
          />
        </Setting>
      </FoldCard>

      <FoldCard
        label="CI jobs"
        title={<>CI jobs <SetBadge overridden={settings.ciJobs.overridden} /></>}
        summary={ciSummary(d.ciJobs)}
      >
                <div className={muted}>
          Choose the CI jobs a review waits for. A blocking job that has not passed holds approval back. A job read as log or report
          also gives the review its output.
        </div>
        <CIJobsEditor value={d.ciJobs} onChange={(v) => set("ciJobs", v)} names={ciNames} github={platform === "github"} disabled={disabled} />
      </FoldCard>

      {canSetLinks && (
        <FoldCard
        label="Linked repositories"
        title={<>Linked repositories <SetBadge overridden={settings.linkedReposEnabled.overridden || settings.linkedRepos.overridden} /></>}
        summary={platform === "github" ? linksSummary(d) : "GitHub only"}
      >
                    {platform === "github" ? (
            <LinkedReposEditor
              enabled={d.linkedReposEnabled}
              onEnabled={(v) => set("linkedReposEnabled", v)}
              links={d.linkedRepos}
              onLinks={(v) => set("linkedRepos", v)}
              linkable={linkable}
              onSearch={onSearch}
              canAdd={!locked}
              disabled={disabled}
            />
          ) : (
            <div className={muted}>Linked repositories work on GitHub repositories only, for now.</div>
          )}
        </FoldCard>
      )}

      <FoldCard
        label="Comment layout"
        title={<>Comment layout <SetBadge overridden={settings.commentLayout.overridden} /></>}
        summary={d.commentLayout === null ? "the built-in blocks" : countText(d.commentLayout.length, "block") + " shown"}
      >
                <div className={muted}>
          The blocks of the review comment, in order. A block that is not shown is left out. Quiet reviews and the size limit
          can still cut what a block shows.
        </div>
        <CommentLayoutEditor
          value={d.commentLayout}
          // While the repository sets none, its value is the default in effect.
          defaults={settings.commentLayout.overridden ? undefined : settings.commentLayout.value}
          disabled={disabled}
          onChange={(v) => set("commentLayout", v)}
        />
      </FoldCard>

      <FoldCard
        label="Skills"
        title={<>Skills <SetBadge overridden={settings.skills.overridden} /></>}
        summary={d.skillsMode === "default" ? `the global skills (${defaultSkills.length})` : countText(d.skills.length, "skill") + " chosen"}
      >
        <div className={skillRow}>
          <Label className="grow font-normal">
            <input
              type="radio"
              className={radio}
              name="skills-mode"
              checked={d.skillsMode === "default"}
              disabled={disabled || holdsTeamSkills}
              onChange={() => set("skillsMode", "default")}
            />{" "}
            Use the global skills ({defaultSkills.length > 0 ? defaultSkills.join(", ") : "none"})
          </Label>
        </div>
        <div className={skillRow}>
          <Label className="grow font-normal">
            <input
              type="radio"
              className={radio}
              name="skills-mode"
              checked={d.skillsMode === "choose"}
              disabled={disabled}
              onChange={() => set("skillsMode", "choose")}
            />{" "}
            Choose skills
          </Label>
        </div>
        {holdsTeamSkills && !locked && (
          <div className={muted}>Only maintainers of the owner team can remove its skills, so the global skills can't be chosen here.</div>
        )}
        {d.skillsMode === "default" && defaultSkills.length === 0 && (
          <div className={muted}>
            There are no global skills, so this repository gets no skills from the library. Without skills of its own it is
            not reviewed.
          </div>
        )}
        {(d.skillsMode === "choose" || locked) &&
          skillNames.map((s) => (
            <div className={skillRow} key={s}>
              <Switch
                label={`Skill ${s}`}
                checked={used.includes(s)}
                // With no owner team, a team: entry can be switched off, not on.
                disabled={
                  disabled ||
                  d.skillsMode === "default" ||
                  (isTeamSkill(s) && !canSetTeamSkills && !(noOwner && d.skills.includes(s)))
                }
                onChange={(on) => set("skills", on ? [...d.skills, s] : d.skills.filter((x) => x !== s))}
              />
              <b className="min-w-0 grow font-semibold">{s}</b>
              <Src>
                {library.includes(s)
                  ? "library"
                  : isTeamSkill(s)
                    ? teamNames.includes(s)
                      ? "team"
                      : noOwner
                        ? "no owner team"
                        : "not in the team"
                    : "not in the library"}
              </Src>
            </div>
          ))}
        <div className={cn(muted, total > skillBudget && "text-bad")}>
          Total {bytesText(total)} of {bytesText(skillBudget)}
          {total > skillBudget && ": a review takes at most that much library skill text."}
        </div>
        {goneGlobal.length > 0 && (
          <div className={muted}>
            {goneGlobal.join(", ")} {goneGlobal.length === 1 ? "is" : "are"} no longer in the library. Saving a change to the
            skills removes {goneGlobal.length === 1 ? "it" : "them"} from this repository.
          </div>
        )}
        {goneTeam.length > 0 && <div className={muted}>{goneTeamNote(goneTeam, noOwner, mayRemoveTeam)}</div>}
      </FoldCard>

      <FoldCard
        label="Rule sets"
        title={<>Rule sets <SetBadge overridden={settings.ruleSets?.overridden ?? false} /></>}
        summary={d.ruleSetsMode === "default" ? `the global rule sets (${defaultRuleSets.length})` : countText(d.ruleSets.length, "rule set") + " chosen"}
      >
        <div className={skillRow}>
          <Label className="grow font-normal">
            <input
              type="radio"
              className={radio}
              name="rule-sets-mode"
              checked={d.ruleSetsMode === "default"}
              disabled={disabled}
              onChange={() => set("ruleSetsMode", "default")}
            />{" "}
            Use the global rule sets ({defaultRuleSets.length > 0 ? defaultRuleSets.join(", ") : "none"})
          </Label>
        </div>
        <div className={skillRow}>
          <Label className="grow font-normal">
            <input
              type="radio"
              className={radio}
              name="rule-sets-mode"
              checked={d.ruleSetsMode === "choose"}
              disabled={disabled}
              onChange={() => set("ruleSetsMode", "choose")}
            />{" "}
            Choose rule sets
          </Label>
        </div>
        {d.ruleSetsMode === "choose" &&
          (ruleLibrary === null ? (
            <Loading />
          ) : (
            <RuleSetPicker
              label="Rule sets"
              library={ruleLibrary}
              selected={d.ruleSets}
              disabled={disabled}
              onChange={(v) => set("ruleSets", v)}
            />
          ))}
        <div className={muted}>
          After the repository's own .pergent/rules.yaml, in this order. The first entry that matches a file gives it its rule;
          a rule never says what is blocking.
        </div>
      </FoldCard>

      <FoldCard
        label="Built-in rules"
        title={<>Built-in rules <SetBadge overridden={settings.builtInRules?.overridden ?? false} /></>}
        summary={d.builtInRules.length === 0 ? "none enabled" : `${d.builtInRules.length} enabled: ${d.builtInRules.join(", ")}`}
      >
                <div className={muted}>
          pergent's own path rules, after the repository's and the rule sets'. Each one adds its text to the runs on its files, so
          enable only the ones you need. None is enabled by default.
        </div>
        {builtInsOff !== "" && (
          <div className={cn(muted, d.builtInRules.length > 0 && "problem text-bad")}>{builtInsOff}</div>
        )}
        {builtIns === "loading" && <Loading />}
        {builtIns === "error" && (
          <div className={muted}>
            The built-in rules can't be read now{d.builtInRules.length > 0 && `. Enabled: ${d.builtInRules.join(", ")}`}.
          </div>
        )}
        {Array.isArray(builtIns) && (
          <BuiltInRulePicker rules={builtIns} selected={d.builtInRules} disabled={disabled} onChange={(v) => set("builtInRules", v)} />
        )}
      </FoldCard>

      <FoldCard
        label="Skills in the repository"
        title="Skills in the repository"
        summary={d.repoSkills.length === 0 ? ".pergent/skills only" : `.pergent/skills and ${countText(d.repoSkills.length, "skill")} turned on`}
      >
        <div className={skillRow}>
          <span className="grow">
            <b className="font-semibold">.pergent/skills</b>
          </span>
          <Src>always on</Src>
        </div>
        {detected.status === "loading" && <Loading />}
        {detected.status === "error" && (
          <div className="px-4 py-3">
            <ErrorBox error={detected.error} />
          </div>
        )}
        {detected.status === "ok" &&
          found.map((x) => (
            <div className={skillRow} key={`${x.folder}/${x.name}`}>
              <Switch
                label={`Repository skill ${x.name}`}
                checked={d.repoSkills.includes(x.name)}
                disabled={disabled || (x.problem !== undefined && x.problem !== "" && !d.repoSkills.includes(x.name))}
                onChange={(on) => set("repoSkills", on ? [...d.repoSkills, x.name] : d.repoSkills.filter((n) => n !== x.name))}
              />
              <b className="min-w-0 grow font-semibold">{x.name}</b>
              {x.problem && <span className="text-bad text-xs">{x.problem}</span>}
              <Src>{x.folder}</Src>
            </div>
          ))}
        {detected.status === "ok" &&
          missing.map((n) => (
            <div className={skillRow} key={`missing/${n}`}>
              <Switch
                label={`Repository skill ${n}`}
                checked={d.repoSkills.includes(n)}
                disabled={disabled}
                onChange={(on) => set("repoSkills", on ? [...d.repoSkills, n] : d.repoSkills.filter((x) => x !== n))}
              />
              <b className="min-w-0 grow font-semibold">{n}</b>
              <span className="text-bad text-xs">not found in the repository</span>
            </div>
          ))}
        {detected.status === "ok" && found.length === 0 && missing.length === 0 && (
          <div className={muted}>No skills in .agents/skills, .claude/skills or .github/skills.</div>
        )}
        <div className={muted}>
          Skills in .agents/skills, .claude/skills and .github/skills run only when turned on here; .pergent/skills always runs.
          A skill in a repository folder replaces a library skill of the same name. Only the SKILL.md text of a skill is used:
          its other files are ignored.
        </div>
      </FoldCard>

      <FoldCard
        label="Review Job"
        title="Review Job"
        summary={jobSummary(d)}
      >
                <Setting
          name="Timeout (seconds)"
          overridden={settings.jobTimeoutSeconds.overridden}
          help="How long one review may run, 60 to 7200. Empty: the global value."
        >
          <Input
            type="text"
            inputMode="numeric"
            aria-label="Timeout (seconds)"
            value={d.jobTimeoutSeconds}
            disabled={disabled}
            onChange={(e) => set("jobTimeoutSeconds", e.target.value)}
          />
        </Setting>
        <Setting
          name="Max steps"
          overridden={settings.maxTurns.overridden}
          help="Steps each review run may take before pergent stops it; each step can call several tools. Empty: the global value."
        >
          <Input
            type="text"
            inputMode="numeric"
            aria-label="Max steps"
            value={d.maxTurns}
            disabled={disabled}
            onChange={(e) => set("maxTurns", e.target.value)}
          />
        </Setting>
        <Setting
          name="Memory limit"
          overridden={settings.jobMemory.overridden}
          help="Raise it if reviews run out of memory, for example 6Gi. Empty: the global value."
        >
          <Input
            type="text"
            aria-label="Memory limit"
            placeholder="none"
            value={d.jobMemory}
            disabled={disabled}
            onChange={(e) => set("jobMemory", e.target.value)}
          />
        </Setting>
        <Setting
          name="Re-run cap per MR/PR"
          overridden={settings.rerunLimitPerMR.overridden}
          help="The most re-runs (buttons and comments) of one merge request or pull request in a UTC day, 1 to 1000. Pushes always run. Empty: the global value."
        >
          <Input
            type="number"
            aria-label="Re-run cap per MR/PR (per day)"
            min={1}
            max={1000}
            step={1}
            value={d.rerunLimitPerMR}
            disabled={locked || busy}
            readOnly={!canSetCaps}
            onChange={(e) => set("rerunLimitPerMR", e.target.value)}
          />
        </Setting>
        <Setting
          name="Re-run cap per repository"
          overridden={settings.rerunLimitPerRepo.overridden}
          help="The most re-runs across the whole repository in a UTC day, 1 to 1000. Empty: the global value."
        >
          <Input
            type="number"
            aria-label="Re-run cap per repository (per day)"
            min={1}
            max={1000}
            step={1}
            value={d.rerunLimitPerRepo}
            disabled={locked || busy}
            readOnly={!canSetCaps}
            onChange={(e) => set("rerunLimitPerRepo", e.target.value)}
          />
        </Setting>
        {!locked && !canSetCaps && (
          <div className={muted}>Only admins of this repository change its re-run caps.</div>
        )}
        {!locked && (
          <div className={footClass}>
            <Button type="button" variant="destructive-outline" size="sm" disabled={busy} onClick={onReset}>
              Clear all settings
            </Button>
            {!dirty && !problem && <span className="text-muted-foreground text-sm">All changes are saved.</span>}
          </div>
        )}
        {locked && (
          <div className={cn(footClass, "text-muted-foreground text-sm")}>
            This repository is listed in pergent.sh's config; change it there.
          </div>
        )}
      </FoldCard>
      {/* Save sits in a bar that stays at the bottom of the window while the
          draft differs from what is saved. It covers the cards above; the
          model lists, Reviewers and Teams below save on their own. */}
      {!locked && (dirty || problem !== "") && (
        <SaveBar
          problem={problem}
          busy={busy}
          onDiscard={() => {
            setD(initial);
            setProblem("");
          }}
          onSave={submit}
        />
      )}
    </Locked.Provider>
  );
}

// The classes of the tab's rows. "set", "name" and "skill" stay as names
// the tests find the rows by.
const setRow = "set grid grid-cols-1 items-center gap-4 border-b px-4 py-3.5 last:border-b-0 sm:grid-cols-[1fr_280px]";
const setName = "name flex flex-wrap items-center gap-1.5 text-sm font-semibold";
const setHelp = "text-muted-foreground mt-0.5 text-sm";
const skillRow = "skill flex items-center gap-2.5 border-b px-4 py-2.5 text-sm last:border-b-0";
const muted = "text-muted-foreground border-b px-4 py-3 text-sm last:border-b-0";
const footClass = "bg-muted/40 flex items-center gap-3 border-t px-4 py-3";
const radio = "accent-primary size-4";

// Locked is true inside the form of a repository the config file sets up:
// every badge there says "config file".
const Locked = createContext(false);

// SetBadge says whether a setting is set on this repository, comes from the
// global level, or comes from the config file.
function SetBadge({ overridden }: { overridden: boolean }) {
  const locked = useContext(Locked);
  return <SourceBadge source={locked ? "config" : overridden ? "here" : "global"} />;
}

// Src is where a skill comes from, as a quiet badge. "src" stays as a name
// the tests read.
function Src({ children }: { children: ReactNode }) {
  return (
    <Badge variant="outline" className="src text-muted-foreground font-normal">
      {children}
    </Badge>
  );
}

function Setting({ name, overridden, help, children }: { name: string; overridden: boolean; help: string; children: ReactNode }) {
  return (
    <div className={setRow}>
      <div>
        <div className={setName}>
          {name} <SetBadge overridden={overridden} />
        </div>
        <div className={setHelp}>{help}</div>
      </div>
      <div className="grid gap-1.5">{children}</div>
    </div>
  );
}

// goneTeamNote says why team: entries the owner team doesn't have fail a
// review, and who can remove them.
function goneTeamNote(names: string[], noOwner: boolean, mayRemove: boolean): string {
  const one = names.length === 1;
  const why = noOwner
    ? `${one ? "It is a team skill" : "They are team skills"}, and this repository has no owner team.`
    : `${one ? "It is" : "They are"} not in the owner team's skills.`;
  const fix = mayRemove
    ? `Saving a change to the skills removes ${one ? "it" : "them"}.`
    : `Only maintainers of the owner team and admins can remove ${one ? "it" : "them"}.`;
  return `${names.join(", ")}: ${why} Reviews fail until ${one ? "it is" : "they are"} removed. ${fix}`;
}
