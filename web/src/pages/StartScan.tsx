import { useMutation, useQuery, useQueryClient, type UseMutationResult } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";

import { Button, buttonVariants } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";

import { ApiError, api, paths, type CategoryKey, type SecurityMode, type SecurityScanView, type SecurityStartView, type SecurityView } from "../api";
import { useWrite } from "../layout/write";
import { securityCategories } from "../securityCategories";
import { ErrorBox, Loading, count, duration } from "../ui";
import { scanHref } from "./SecurityScans";

// StartBody is what Start scan posts: the picked categories in contract order
// (none: a full scan), the mode, and the scan to continue from for Continue.
type StartBody = { categories: CategoryKey[]; mode: SecurityMode; continueFrom?: string };

// cardClass is a card; headClass is its title bar.
const cardClass = "mb-4 gap-0 overflow-hidden py-0";
const headClass = "border-b py-3 [.border-b]:pb-3";
const bodyClass = "px-4 py-3 text-sm";
const optionClass = "flex items-center gap-2 py-0.5";

// StartScan is the Start scan page (?tab=security&start=1): what a scan
// would use, the categories, the mode, and Start. A person who may not start
// a scan now sees why and a link back, with no form. After a start the new
// scan's page opens. The start lives here, not in the form: a 409 usually
// means a scan is active, the refresh then drops the form, and the error must
// stay readable.
export default function StartScan({ instance, project, paused }: { instance: string; project: string; paused: boolean }) {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const client = useQueryClient();
  const write = useWrite();
  const key = ["security", instance, project];
  // The same query as the tab, which asks again while a scan is active.
  const security = useQuery({
    queryKey: key,
    queryFn: () => api.get<SecurityView>(paths.apiRepoSecurity(instance, project)),
  });
  // The tab's address with no start: Back, Cancel and the scan pages keep the
  // findings list's filters.
  const rest = new URLSearchParams(params);
  rest.delete("start");
  rest.delete("scan");
  rest.delete("finding");
  rest.set("tab", "security");
  const backHref = `${paths.repo(instance, project)}?${rest.toString()}`;
  // A start, or a refusal, changes the tab and the scans list.
  const refresh = () => {
    void client.invalidateQueries({ queryKey: ["security-scans", instance, project] });
    return client.invalidateQueries({ queryKey: key });
  };
  const start = useMutation({
    mutationFn: (body: StartBody) => write<{ scan: SecurityScanView }>("POST", paths.apiRepoSecurityScans(instance, project), body),
    onSuccess: (data) => {
      void refresh();
      // The Security scans page and the Overview's Recent security scans
      // change too.
      for (const k of ["security-scan-list", "overview"]) void client.invalidateQueries({ queryKey: [k] });
      // Replace: Back from the new scan goes to the tab, not to this page.
      navigate(scanHref(instance, project, rest, data.scan.id), { replace: true });
    },
    onError: refresh,
  });
  const back = (
    <Link className="text-muted-foreground mb-3 inline-block text-sm hover:underline" to={backHref}>
      ← Security
    </Link>
  );
  if (security.isPending) return <Loading />;
  if (security.isError)
    return (
      <>
        {back}
        <ErrorBox error={security.error} onRetry={() => void security.refetch()} />
      </>
    );
  const v = security.data;
  const why = reason(v, paused);
  // A refusal stays on the page, with a link to the active scan when the
  // answer names one.
  const busy = refusedFor(start.error);
  const refusal = start.isError && (
    <div className="mb-4 flex flex-wrap items-start gap-3" role="note" aria-label="Start scan refused">
      <div className="min-w-0 grow">
        <ErrorBox error={start.error} />
      </div>
      {busy && (
        <Link className={buttonVariants({ variant: "outline", size: "sm" })} to={scanHref(instance, project, rest, busy.id)}>
          {`Open scan ${busy.number}`}
        </Link>
      )}
    </div>
  );
  return (
    <>
      {back}
      <h2 className="text-lg font-semibold">Start a security scan</h2>
      <p className="text-muted-foreground mb-4 text-sm">The scan reads the default branch and runs as a Job.</p>
      {why !== null ? (
        <>
          <p className="mb-4 text-sm">{why}</p>
          {refusal}
        </>
      ) : (
        <StartForm s={v.start} start={start} backHref={backHref} refusal={refusal} />
      )}
    </>
  );
}

// reason is why the person may not start a scan now, in the summary's own
// words, or null when they may.
function reason(v: SecurityView, paused: boolean): string | null {
  if (!v.canManage) return "Only maintainers of this repository and admins can start a scan.";
  if (v.running) return v.running.state === "queued" ? `Scan ${v.running.number} is queued.` : `Scan ${v.running.number} is running.`;
  if (v.startOff !== "") return v.startOff;
  if (paused) return "Scans are off while the repository is paused.";
  if (!v.canStart) return "A scan cannot start now.";
  return null;
}

// refusedFor is the scan a 409 of Start is about (the active one), or null.
function refusedFor(err: unknown): { id: string; number: number } | null {
  if (!(err instanceof ApiError) || err.status !== 409) return null;
  const scan = (err.body as { scan?: Partial<SecurityScanView> } | undefined)?.scan;
  if (!scan || typeof scan.id !== "string" || typeof scan.number !== "number") return null;
  return { id: scan.id, number: scan.number };
}

// StartForm is the facts, the categories, the mode and the buttons. It starts
// from the defaults: nothing ticked, and Continue only when the server says
// so and there is a scan to continue from.
function StartForm({
  s,
  start,
  backHref,
  refusal,
}: {
  s: SecurityStartView;
  start: UseMutationResult<{ scan: SecurityScanView }, Error, StartBody>;
  backHref: string;
  refusal: ReactNode;
}) {
  const [picked, setPicked] = useState<ReadonlySet<CategoryKey>>(new Set());
  const [mode, setMode] = useState<SecurityMode>(s.continueFrom !== null && s.defaultMode === "continue" ? "continue" : "fresh");
  const scopeOn = s.scopeOff === "";
  const toggle = (key: CategoryKey) =>
    setPicked((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      return next;
    });
  // pickAll ticks (on) or unticks (off) every key of a group.
  const pickAll = (keys: CategoryKey[], on: boolean) =>
    setPicked((prev) => {
      const next = new Set(prev);
      for (const k of keys) {
        if (on) next.add(k);
        else next.delete(k);
      }
      return next;
    });
  const submit = () => {
    if (!scopeOn) {
      start.mutate({ categories: [], mode: "fresh" });
      return;
    }
    const categories = securityCategories.filter((c) => picked.has(c.key)).map((c) => c.key);
    if (mode === "continue" && s.continueFrom !== null) start.mutate({ categories, mode, continueFrom: s.continueFrom.id });
    else start.mutate({ categories, mode: "fresh" });
  };
  return (
    <>
      <StartFacts s={s} />
      {scopeOn ? <StartScope s={s} picked={picked} toggle={toggle} pickAll={pickAll} mode={mode} setMode={setMode} /> : <p className="mb-4 text-sm">{s.scopeOff}</p>}
      {refusal}
      <div className="flex justify-end gap-2">
        <Link className={buttonVariants({ variant: "outline" })} to={backHref}>
          Cancel
        </Link>
        <Button type="button" disabled={start.isPending} onClick={submit}>
          Start scan
        </Button>
      </div>
    </>
  );
}

// stepsText is a step limit, or the skill's own.
const stepsText = (fromSkill: boolean, n: number) => (fromSkill ? `from the skill (${n})` : String(n));

// StartFacts is what a scan would use and what the last one cost.
function StartFacts({ s }: { s: SecurityStartView }) {
  return (
    <Card role="region" aria-label="What it uses" className={cardClass}>
      <CardHeader className={headClass}>
        <CardTitle>What it uses</CardTitle>
      </CardHeader>
      <ul className={bodyClass}>
        <li>Model: {s.model !== "" ? s.model : "none available"}</li>
        <li>Steps, main agent: {stepsText(s.maxStepsFromSkill, s.maxSteps)}</li>
        <li>Steps, sub-agents: {stepsText(s.subagentMaxStepsFromSkill, s.subagentMaxSteps)}</li>
        <li>Timeout: {duration(s.timeoutSeconds)}</li>
        <li>
          {s.lastTokens !== null && s.lastSeconds !== null
            ? `Last scan: ${count(s.lastTokens)} tokens in ${duration(s.lastSeconds)}`
            : "No earlier scan to compare."}
        </li>
      </ul>
    </Card>
  );
}

// StartScope is the categories to pick, in 2 groups with Select all and
// Clear each, and the mode. None ticked is a full scan. Continue is offered
// only with a scan to continue from.
function StartScope({
  s,
  picked,
  toggle,
  pickAll,
  mode,
  setMode,
}: {
  s: SecurityStartView;
  picked: ReadonlySet<CategoryKey>;
  toggle: (key: CategoryKey) => void;
  pickAll: (keys: CategoryKey[], on: boolean) => void;
  mode: SecurityMode;
  setMode: (mode: SecurityMode) => void;
}) {
  // With no scan to continue from (it can go away while the page is open),
  // Fresh is the mode shown and the one Start sends.
  const shown: SecurityMode = s.continueFrom === null ? "fresh" : mode;
  const group = (title: string, domain: boolean) => {
    const cats = securityCategories.filter((c) => c.domain === domain);
    const keys = cats.map((c) => c.key);
    // The group's name is its title alone, not its buttons' text too. Each
    // button's name says its group, as both groups have the same 2 buttons.
    return (
      <fieldset aria-label={title} className="min-w-0">
        <legend className="mb-1 flex w-full flex-wrap items-center gap-3">
          <span className="font-medium">{title}</span>
          <Button
            type="button"
            variant="link"
            size="sm"
            className="h-auto p-0"
            aria-label={`Select all ${title}`}
            onClick={() => pickAll(keys, true)}
          >
            Select all
          </Button>
          <Button
            type="button"
            variant="link"
            size="sm"
            className="h-auto p-0"
            aria-label={`Clear ${title}`}
            onClick={() => pickAll(keys, false)}
          >
            Clear
          </Button>
        </legend>
        {cats.map((c) => (
          <label key={c.key} className={optionClass}>
            <input type="checkbox" checked={picked.has(c.key)} onChange={() => toggle(c.key)} />
            {c.label}
          </label>
        ))}
      </fieldset>
    );
  };
  return (
    <>
      <Card role="region" aria-label="Categories" className={cardClass}>
        <CardHeader className={headClass}>
          <CardTitle>Categories</CardTitle>
        </CardHeader>
        <div className={bodyClass}>
          <p className="text-muted-foreground mb-3">None ticked: a full scan.</p>
          <div className="grid gap-4 md:grid-cols-2">
            {group("Core classes", false)}
            {group("Domains", true)}
          </div>
        </div>
      </Card>
      <Card role="region" aria-label="Mode" className={cardClass}>
        <CardHeader className={headClass}>
          <CardTitle>Mode</CardTitle>
        </CardHeader>
        <fieldset aria-label="Mode" className={bodyClass}>
          {s.continueFrom !== null && (
            <label className={optionClass}>
              <input type="radio" name="scan-mode" checked={shown === "continue"} onChange={() => setMode("continue")} />
              {`Continue from scan #${s.continueFrom.number}`}
            </label>
          )}
          <label className={optionClass}>
            <input type="radio" name="scan-mode" checked={shown === "fresh"} onChange={() => setMode("fresh")} />
            Fresh
          </label>
        </fieldset>
      </Card>
    </>
  );
}
