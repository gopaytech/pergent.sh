import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";

import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { Label } from "@/components/ui/label";

import {
  ApiError,
  api,
  isStatus,
  paths,
  type BuiltInFit,
  type ChecklistItem,
  type ChecklistSection,
  type ChecklistState,
  type NoiseFile,
  type ReadinessView,
  type ScanView,
} from "../api";
import { useWrite } from "../layout/write";
import { ErrorBox, Loading, Pill, bytesText, type Tone } from "../ui";

// How often the tab asks again while a scan is queued or running.
export const pollMs = 5_000;

// The noise list shows this many paths; the API already stops there.
const noiseShown = 50;

// cardClass is a card of rows; headClass is its title bar.
const cardClass = "mb-4 gap-0 overflow-hidden py-0";
const headClass = "border-b py-3 [.border-b]:pb-3";

// whyClass is the muted text under a check's title; fixClass is the text to
// paste or run.
const whyClass = "prose text-muted-foreground text-sm";
const fixClass = "bg-muted/50 mt-1.5 rounded-md border px-3 py-2 font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]";

// checkClass is a tick box with its label; boxClass is the box.
const checkClass = "leading-snug font-normal";
const boxClass = "accent-primary size-4 shrink-0";

const stateLabel: Record<ChecklistState, [Tone, string]> = {
  passed: ["ok", "Passed"],
  warning: ["warn", "Warning"],
  missing: ["bad", "Missing"],
  // Couldn't check is never green.
  unknown: ["grey", "Couldn't check"],
};

const sectionTitle: Record<string, string> = {
  context: "Project context",
  process: "Ownership and process",
  skills: "Skill fit",
  size: "Size and noise",
};

const itemTitle: Record<string, string> = {
  agent_file: "Agent context file (AGENTS.md or CLAUDE.md)",
  readme: "README",
  contributing: "Contributing guide",
  instructions: "Review instructions (.pergent/instructions.md)",
  codeowners: "CODEOWNERS",
  approvals: "Approvals needed to merge",
  protected: "Default branch protected",
  required_checks: "Required checks before merge",
  ci_actions: "Actions read access for CI jobs",
  ci_check_runs: "Check run events for CI jobs",
  skill_match: "Skills that match files",
  skills_unmatched: "Assigned skills that match nothing",
  languages: "Languages no skill covers",
  noise: "Generated, vendored and very large files",
  budget: "Skills plus instructions size",
};

// Readiness is a repository's readiness scan: what the last scan found, with
// why it matters and the fix, and Scan now for maintainers and admins. Every
// string in it comes from a scan and is shown as text.
// paused: a paused repository is not scanned, and the page says so instead
// of offering a scan it can't run.
export default function Readiness({ instance, project, paused = false }: { instance: string; project: string; paused?: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  const key = ["readiness", instance, project];
  // The tab asks again every 5 seconds while a scan is active, and not at all
  // otherwise. Leaving the tab ends the query's observer, so it stops there too.
  const readiness = useQuery({
    queryKey: key,
    queryFn: () => api.get<ReadinessView>(paths.apiRepoReadiness(instance, project)),
    refetchInterval: (q) => (q.state.data?.active ? pollMs : false),
  });
  const [note, setNote] = useState("");

  // What a scan or a save changes elsewhere: the Setup tab's needs-attention rows and the
  // repositories' health.
  const refreshAround = useCallback(() => {
    client.invalidateQueries({ queryKey: ["repo", instance] });
    client.invalidateQueries({ queryKey: ["repositories"] });
  }, [client, instance]);

  // A scan that just ended may have raised or cleared setup checks.
  const wasActive = useRef(false);
  const isActive = readiness.data ? readiness.data.active !== null : undefined;
  useEffect(() => {
    if (isActive === undefined) return;
    if (wasActive.current && !isActive) refreshAround();
    wasActive.current = isActive;
  }, [isActive, refreshAround]);

  const scanNow = useMutation({
    mutationFn: () => write<{ scan: ScanView }>("POST", paths.apiRepoReadinessScan(instance, project), {}),
    onMutate: () => setNote(""),
    onSuccess: () => client.invalidateQueries({ queryKey: key }),
    // 409: a scan is already queued or running; the tab shows it next.
    onError: (err) => {
      if (isStatus(err, 409)) client.invalidateQueries({ queryKey: key });
    },
  });

  // A save of the ticked suggestions: {skills} or {builtInRules}.
  const apply = useMutation({
    mutationFn: (body: { skills: string[] } | { builtInRules: string[] }) => write("PUT", paths.apiRepoSettings(instance, project), body),
    onMutate: () => setNote(""),
    onSuccess: () => {
      client.invalidateQueries({ queryKey: key });
      client.invalidateQueries({ queryKey: ["inputs", instance, project] });
      refreshAround();
      setNote("Saved.");
    },
  });

  if (readiness.isPending) return <Loading />;
  if (readiness.isError) return <ErrorBox error={readiness.error} />;
  const v = readiness.data;
  const scanning = v.active !== null;

  return (
    <>
      <Card role="region" aria-label="Scan" className="mb-4 gap-3 px-4 py-4">
        <div className="flex flex-wrap items-center gap-3 text-sm">
          <div className="min-w-0 grow">
            {scanning && <div role="status">Scanning…</div>}
            {v.latest ? <TopLine scan={v.latest} /> : !scanning && <div>Not scanned yet</div>}
          </div>
          {v.canScan && (
            <Button type="button" variant="outline" size="sm" disabled={scanning || scanNow.isPending} onClick={() => scanNow.mutate()}>
              Scan now
            </Button>
          )}
        </div>
        <ScanError error={scanNow.isError ? scanNow.error : null} />
        {note && <div className="text-ok text-sm">{note}</div>}
      </Card>
      {apply.isError && (
        <div className="mb-4">
          <ErrorBox error={apply.error} />
        </div>
      )}
      {v.checklist === null ? (
        <Card className="text-muted-foreground px-4 py-8 text-center text-sm">
          {scanning
            ? "The first scan is running."
            : v.canScan
              ? "Scan this repository to see what it needs."
              : paused
                ? "This repository is paused, so it is not scanned. Switch it on to scan it."
                : "Not scanned yet. A maintainer or an admin of this repository can scan it."}
        </Card>
      ) : (
        <>
          <Checklist
            view={v}
            checklist={v.checklist}
            saving={apply.isPending}
            onApply={(skills, saved) => apply.mutate({ skills }, { onSuccess: saved })}
          />
          <BuiltInSuggestions
            view={v}
            suggested={v.checklist.suggestedBuiltInRules}
            saving={apply.isPending}
            onApply={(builtInRules, saved) => apply.mutate({ builtInRules }, { onSuccess: saved })}
          />
        </>
      )}
    </>
  );
}

// Checklist is one card per check. The suggested skills sit with Skill fit.
function Checklist({
  view,
  checklist,
  saving,
  onApply,
}: {
  view: ReadinessView;
  checklist: NonNullable<ReadinessView["checklist"]>;
  saving: boolean;
  onApply: (skills: string[], saved: () => void) => void;
}) {
  const suggestions = <Suggestions view={view} suggested={checklist.suggested} saving={saving} onApply={onApply} />;
  const hasSkills = checklist.sections.some((s) => s.key === "skills");
  return (
    <>
      {checklist.sections.map((s) => (
        <Section key={s.key} section={s}>
          {s.key === "skills" && suggestions}
        </Section>
      ))}
      {!hasSkills && checklist.suggested.length > 0 && <Card className={cardClass}>{suggestions}</Card>}
    </>
  );
}

// scannedAgo is how long before now t was, in whole days, hours or minutes.
function scannedAgo(t: string, now = Date.now()): string {
  const min = Math.floor((now - new Date(t).getTime()) / 60_000);
  if (Number.isNaN(min) || min < 1) return "less than a minute";
  const unit = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`;
  if (min < 60) return unit(min, "minute");
  const h = Math.floor(min / 60);
  if (h < 24) return unit(h, "hour");
  return unit(Math.floor(h / 24), "day");
}

// TopLine is "Scanned 3 days ago, by alice (gitlab main), at commit abcdef1",
// or "Last scan failed 3 days ago: <error>" for a scan that failed.
function TopLine({ scan }: { scan: ScanView }) {
  if (scan.state === "failed") {
    // The error is the Job's text: shown as text.
    const age = scannedAgo(scan.finishedAt ?? scan.queuedAt);
    return (
      <div className="prose text-muted-foreground">
        {scan.error ? `Last scan failed ${age} ago: ${scan.error}` : `Last scan failed ${age} ago.`}
      </div>
    );
  }
  const who =
    scan.startedBy === "switch-on"
      ? "when the repository was switched on"
      : scan.startedBy === "upgrade"
        ? "after the upgrade"
        : `by ${scan.startedBy}`;
  const at = scan.commit ? `, at commit ${scan.commit.slice(0, 7)}` : "";
  return <div className="text-muted-foreground">{`Scanned ${scannedAgo(scan.finishedAt ?? scan.queuedAt)} ago, ${who}${at}`}</div>;
}

// ScanError says why Scan now didn't queue a scan. The wait comes from
// waitSeconds, rounded up to whole minutes.
function ScanError({ error }: { error: unknown }) {
  if (error === null) return null;
  if (isStatus(error, 409))
    return (
      <Alert variant="destructive" className="block">
        A scan is already running.
      </Alert>
    );
  if (isStatus(error, 429)) {
    const wait = (error as ApiError).body as { waitSeconds?: unknown } | undefined;
    if (typeof wait?.waitSeconds === "number" && wait.waitSeconds > 0) {
      const minutes = Math.ceil(wait.waitSeconds / 60);
      return (
        <Alert variant="destructive" className="block">
          Try again in {minutes} {minutes === 1 ? "minute" : "minutes"}.
        </Alert>
      );
    }
  }
  return <ErrorBox error={error} />;
}

function Section({ section, children }: { section: ChecklistSection; children?: ReactNode }) {
  const title = sectionTitle[section.key] ?? section.key;
  return (
    <Card role="region" aria-label={title} className={cardClass}>
      <CardHeader className={headClass}>
        <CardTitle>{title}</CardTitle>
      </CardHeader>
      {section.items.map((it) => (
        <Item key={it.key} item={it} />
      ))}
      {children}
    </Card>
  );
}

function Item({ item }: { item: ChecklistItem }) {
  const [tone, label] = stateLabel[item.state] ?? ["grey", "Couldn't check"];
  const noise = item.noise ?? [];
  return (
    <div className="flex items-start gap-3 border-b px-4 py-3 text-sm last:border-b-0">
      <Pill tone={tone}>{label}</Pill>
      <div className="grid min-w-0 grow gap-0.5">
        <div className="font-medium">{itemTitle[item.key] ?? item.key}</div>
        {item.reason && <div className={whyClass}>{item.reason}</div>}
        {item.why && <div className={whyClass}>{item.why}</div>}
        {item.list && item.list.length > 0 && (
          <ul className="text-muted-foreground list-disc pl-5 text-sm">
            {item.list.map((l, i) => (
              <li key={i} className="prose">
                {l}
              </li>
            ))}
          </ul>
        )}
        {noise.length > 0 && <NoiseList noise={noise} more={item.more ?? 0} />}
        {item.fix && <pre className={fixClass}>{item.fix}</pre>}
      </div>
    </div>
  );
}

// NoiseList is the files a review reads that look like noise: at most 50, and
// the count of the rest (what the API left out and what this page cuts).
function NoiseList({ noise, more }: { noise: NoiseFile[]; more: number }) {
  const shown = noise.slice(0, noiseShown);
  const rest = more + (noise.length - shown.length);
  return (
    <ul className="text-muted-foreground list-disc pl-5 text-sm">
      {shown.map((n, i) => (
        <li key={i} className="prose">
          <span className="font-mono text-xs">{n.path}</span> · {n.why} · {bytesText(n.size)}
          {n.skills && n.skills.length > 0 && <> · skills: {n.skills.join(", ")}</>}
        </li>
      ))}
      {rest > 0 && <li>and {rest} more</li>}
    </ul>
  );
}

// The skills line a config-file repository pastes.
const skillsLine = (names: string[]) => `skills: [${names.join(", ")}]`;

// Suggestions are the library skills that fit the files and are not on. A
// maintainer or admin ticks some and saves them with the skills already on; a
// config-file repository gets the line to paste instead of the button.
function Suggestions({
  view,
  suggested,
  saving,
  onApply,
}: {
  view: ReadinessView;
  suggested: string[];
  saving: boolean;
  onApply: (skills: string[], saved: () => void) => void;
}) {
  const [ticked, setTicked] = useState<string[]>([]);
  if (suggested.length === 0) return null;
  const choose = view.configRepo || view.canScan;
  // The ticked names still suggested, in the order of the suggestions; a skill
  // already on is not added twice.
  const picked = suggested.filter((s) => ticked.includes(s) && !view.applyBase.includes(s));
  const list = [...view.applyBase, ...picked];
  const save = () => {
    if (view.followsDefaults && !window.confirm("This repository will stop following the default skill list.")) return;
    onApply(list, () => setTicked([]));
  };
  return (
    <div className="grid gap-2 border-t px-4 py-3 text-sm" aria-label="Suggested skills">
      <h3 className="text-muted-foreground text-[13px] font-semibold">Suggested skills</h3>
      {suggested.map((s) =>
        choose ? (
          <Label className={checkClass} key={s}>
            <input
              type="checkbox"
              className={boxClass}
              checked={ticked.includes(s)}
              onChange={(e) => setTicked(e.target.checked ? [...ticked, s] : ticked.filter((t) => t !== s))}
            />
            {s}
          </Label>
        ) : (
          <div key={s}>{s}</div>
        ),
      )}
      {view.configRepo ? (
        <>
          <div className="text-muted-foreground">This repository is set up in the config file. Paste this line there:</div>
          <pre className={fixClass}>{skillsLine(list)}</pre>
        </>
      ) : (
        view.canScan && (
          <div>
            <Button type="button" size="sm" disabled={picked.length === 0 || saving} onClick={save}>
              Use these skills
            </Button>
          </div>
        )
      )}
    </div>
  );
}

// The built_in_rules line a config-file repository pastes.
const builtInRulesLine = (names: string[]) => `built_in_rules: [${names.join(", ")}]`;

const filesText = (n: number) => `${n} ${n === 1 ? "file" : "files"}`;

// BuiltInSuggestions are the built-in rules whose globs match files of the
// scan and that are not enabled, most files first. It is a suggestion only,
// not a check. A maintainer or admin ticks some and enables them with the
// ones already enabled; a config-file repository gets the line to paste.
function BuiltInSuggestions({
  view,
  suggested,
  saving,
  onApply,
}: {
  view: ReadinessView;
  suggested: BuiltInFit[];
  saving: boolean;
  onApply: (names: string[], saved: () => void) => void;
}) {
  const [ticked, setTicked] = useState<string[]>([]);
  if (suggested.length === 0) return null;
  const choose = view.configRepo || view.canScan;
  // The ticked names still suggested and not enabled yet.
  const picked = suggested.map((f) => f.name).filter((n) => ticked.includes(n) && !view.applyBuiltInBase.includes(n));
  const list = [...view.applyBuiltInBase, ...picked];
  return (
    <Card role="region" aria-label="Suggested built-in rules" className={cardClass}>
      <CardHeader className={headClass}>
        <CardTitle>Suggested built-in rules</CardTitle>
      </CardHeader>
      <div className="grid gap-2 px-4 py-3 text-sm">
        <div className="text-muted-foreground">
          Built-in rules whose globs match files in this repository and that are not enabled. Each one adds its text to the runs on
          its files, so enable only the ones you need.
        </div>
        {suggested.map((f) =>
          choose ? (
            <Label className={checkClass} key={f.name}>
              <input
                type="checkbox"
                className={boxClass}
                aria-label={f.name}
                checked={ticked.includes(f.name)}
                onChange={(e) => setTicked(e.target.checked ? [...ticked, f.name] : ticked.filter((t) => t !== f.name))}
              />
              {f.name} <span className="text-muted-foreground text-xs">{filesText(f.files)}</span>
            </Label>
          ) : (
            <div key={f.name}>
              {f.name} <span className="text-muted-foreground text-xs">{filesText(f.files)}</span>
            </div>
          ),
        )}
        {view.configRepo ? (
          <>
            <div className="text-muted-foreground">This repository is set up in the config file. Paste this line there:</div>
            <pre className={fixClass}>{builtInRulesLine(list)}</pre>
          </>
        ) : (
          view.canScan && (
            <div>
              <Button type="button" size="sm" disabled={picked.length === 0 || saving} onClick={() => onApply(list, () => setTicked([]))}>
                Enable {picked.length} {picked.length === 1 ? "rule" : "rules"}
              </Button>
            </div>
          )
        )}
      </div>
    </Card>
  );
}
