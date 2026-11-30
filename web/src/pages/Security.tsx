import { useMutation, useQuery, useQueryClient, type UseMutationResult } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";

import { Button, buttonVariants } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";

import { api, paths, type CategoryKey, type SecurityMode, type SecurityScanView, type SecurityStartView, type SecurityView } from "../api";
import { useWrite } from "../layout/write";
import { categoriesText, securityCategories } from "../securityCategories";
import { ErrorBox, Loading, Pill, count, duration, type Tone } from "../ui";
import SecurityFinding from "./SecurityFinding";
import SecurityFindings from "./SecurityFindings";
import SecurityScan from "./SecurityScan";
import SecurityScans from "./SecurityScans";

// StartBody is what Start scan posts: the picked categories in contract order
// (none: a full scan), the mode, and the scan to continue from for Continue.
type StartBody = { categories: CategoryKey[]; mode: SecurityMode; continueFrom?: string };

// How often the tab asks again while a scan is queued or running.
export const securityPollMs = 10_000;

// cardClass is a card; headClass is its title bar.
const cardClass = "mb-4 gap-0 overflow-hidden py-0";
const headClass = "border-b py-3 [.border-b]:pb-3";
const lineClass = "border-b px-4 py-3 text-sm last:border-b-0";

const stateTone: Record<SecurityScanView["state"], [Tone, string]> = {
  queued: ["grey", "Queued"],
  running: ["warn", "Running"],
  complete: ["ok", "Complete"],
  partial: ["warn", "Partial"],
  failed: ["bad", "Failed"],
};

// Security is the Security tab of a repository: the last scan, the open
// findings by severity, Start scan and Cancel. Every text of a scan comes
// from the model or the platform and is shown as text. paused: no scan can
// start, and the page says so as a note, not an error. The finding and scan
// pages are this tab with ?finding= or ?scan= in the address.
export default function Security({ instance, project, paused }: { instance: string; project: string; paused: boolean }) {
  const [search] = useSearchParams();
  const finding = Number(search.get("finding"));
  const key = ["security", instance, project];
  // The tab asks again every 10 seconds while a scan is queued or running, and
  // not at all otherwise.
  const security = useQuery({
    queryKey: key,
    queryFn: () => api.get<SecurityView>(paths.apiRepoSecurity(instance, project)),
    refetchInterval: (q) => (q.state.data?.running ? securityPollMs : false),
  });
  // When a scan that was queued or running has ended, the scans list, the
  // findings and every open scan page are stale: ask for them again.
  const client = useQueryClient();
  const running = security.data?.running ?? null;
  const wasRunning = useRef(false);
  useEffect(() => {
    if (wasRunning.current && !running) {
      for (const k of ["security-scans", "security-findings", "security-scan"]) void client.invalidateQueries({ queryKey: [k, instance, project] });
    }
    wasRunning.current = !!running;
  }, [running, client, instance, project]);
  // A finding's page takes the place of the tab's summary and list.
  if (search.has("finding") && Number.isInteger(finding) && finding > 0) {
    return <SecurityFinding instance={instance} project={project} id={finding} paused={paused} />;
  }
  // One page at a time: a finding wins over a scan, and the scan in the
  // address is then ignored. Every link drops the other one.
  const scanId = search.get("scan") ?? "";
  if (scanId !== "") return <SecurityScan instance={instance} project={project} id={scanId} />;
  if (security.isPending) return <Loading />;
  if (security.isError) return <ErrorBox error={security.error} onRetry={() => void security.refetch()} />;
  const v = security.data;
  return <Summary v={v} instance={instance} project={project} paused={paused} queryKey={key} />;
}

function Summary({ v, instance, project, paused, queryKey }: { v: SecurityView; instance: string; project: string; paused: boolean; queryKey: unknown[] }) {
  const client = useQueryClient();
  const write = useWrite();
  // A start or a cancel changes the scans list too.
  const refresh = () => {
    void client.invalidateQueries({ queryKey: ["security-scans", instance, project] });
    return client.invalidateQueries({ queryKey });
  };
  // A start or a cancel that worked also changes the Security scans page and
  // the Overview's Recent security scans.
  const refreshAcross = () => {
    for (const k of ["security-scan-list", "overview"]) void client.invalidateQueries({ queryKey: [k] });
  };
  const [open, setOpen] = useState(false);
  // The start lives here, not in the box: a 409 usually means a scan is
  // active, the refresh then drops the box, and the error must stay readable.
  // The box is closed then too, or it opens by itself when that scan ends.
  const start = useMutation({
    mutationFn: (body: StartBody) => write("POST", paths.apiRepoSecurityScans(instance, project), body),
    onSuccess: () => {
      setOpen(false);
      refreshAcross();
    },
    onSettled: async (_data, error) => {
      await refresh();
      if (error && client.getQueryData<SecurityView>(queryKey)?.running) setOpen(false);
    },
  });
  const cancel = useMutation({
    mutationFn: (id: string) => write("POST", paths.apiRepoSecurityScanCancel(instance, project, id), {}),
    onSuccess: refreshAcross,
    // A 409 means the scan ended meanwhile: the tab shows its end next.
    onSettled: refresh,
  });
  const ask = (scan: SecurityScanView) => {
    if (window.confirm(`Cancel scan ${scan.number}? Its findings so far are kept.`)) cancel.mutate(scan.id);
  };
  const { running, last, counts } = v;
  return (
    <>
      <Card role="region" aria-label="Last scan" className={cardClass}>
        <CardHeader className={headClass}>
          <CardTitle>Last scan</CardTitle>
        </CardHeader>
        {last ? <LastScan scan={last} /> : <div className={lineClass + " text-muted-foreground"}>No scan yet.</div>}
        <div className={lineClass} aria-label="Open findings">
          Critical {counts.critical} · High {counts.high} · Medium {counts.medium} · Low {counts.low} · Needs validation {counts.needsValidation}
        </div>
        <div className={lineClass + " flex flex-wrap items-center gap-3"}>
          {v.canManage && (
            <>
              {running ? (
                <Button type="button" variant="outline" size="sm" disabled>
                  Running
                </Button>
              ) : (
                <StartScan v={v} start={start} open={open} setOpen={setOpen} />
              )}
              {running && (
                <Button type="button" variant="outline" size="sm" disabled={cancel.isPending || running.cancelRequested} onClick={() => ask(running)}>
                  Cancel
                </Button>
              )}
            </>
          )}
          {running && (
            <span role="status" className="text-muted-foreground">
              {running.state === "queued" ? `Scan ${running.number} is queued.` : `Scan ${running.number} is running.`}
              {running.cancelRequested && " Cancelling."}
            </span>
          )}
          {!running && v.canManage && v.startOff !== "" && <span className="text-muted-foreground">{v.startOff}</span>}
          {!running && v.canManage && v.startOff === "" && paused && <span className="text-muted-foreground">Scans are off while the repository is paused.</span>}
        </div>
        {running && start.isError && (
          <div className="flex flex-wrap items-start gap-3 px-4 pb-3" role="note" aria-label="Start scan refused">
            <div className="min-w-0 grow">
              <ErrorBox error={start.error} />
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                start.reset();
                setOpen(false);
              }}
            >
              Dismiss
            </Button>
          </div>
        )}
        {cancel.isError && (
          <div className="px-4 pb-3">
            <ErrorBox error={cancel.error} />
          </div>
        )}
      </Card>
      <SecurityFindings instance={instance} project={project} />
      <SecurityScans instance={instance} project={project} />
    </>
  );
}

// LastScan is the newest ended scan: its state, what it covered and why a
// partial or failed one stopped.
function LastScan({ scan }: { scan: SecurityScanView }) {
  const [tone, label] = stateTone[scan.state];
  const facts = [
    scan.durationSeconds !== null ? duration(scan.durationSeconds) : null,
    scan.tokens ? `${count(scan.tokens.total)} tokens` : null,
    scan.branch !== "" ? scan.branch : null,
    scan.commit !== "" ? scan.commit.slice(0, 7) : null,
    scan.skillName !== "" ? `skill ${scan.skillName}` : null,
    `Categories: ${categoriesText(scan.categories)}`,
  ].filter((f): f is string => f !== null);
  return (
    <div className={lineClass}>
      <div className="flex flex-wrap items-center gap-2">
        <Pill tone={tone}>{label}</Pill>
        <span>{facts.join(" · ")}</span>
      </div>
      {(scan.state === "partial" || scan.state === "failed") && scan.reason !== "" && <div className="mt-1.5">Reason: {scan.reason}</div>}
      {scan.skillUpdated && <div className="text-muted-foreground mt-1.5">Skill updated: some findings may show as new</div>}
      {scan.usageSource === "stream" && <div className="text-muted-foreground mt-1.5">Sub-agent tokens are missing from this count.</div>}
    </div>
  );
}

// stepsText is a step limit, or the skill's own.
const stepsText = (fromSkill: boolean, n: number) => (fromSkill ? `from the skill (${n})` : String(n));

// StartScan is the Start scan button and its confirm box. The trigger is
// Radix's own button: Button, a plain function component on React 18, does
// not pass the ref the focus return needs.
function StartScan({
  v,
  start,
  open,
  setOpen,
}: {
  v: SecurityView;
  start: UseMutationResult<unknown, Error, StartBody>;
  open: boolean;
  setOpen: (open: boolean) => void;
}) {
  const s = v.start;
  const defaultMode: SecurityMode = s.continueFrom !== null && s.defaultMode === "continue" ? "continue" : "fresh";
  const [picked, setPicked] = useState<ReadonlySet<CategoryKey>>(new Set());
  const [mode, setMode] = useState<SecurityMode>(defaultMode);
  const scopeOn = s.scopeOff === "";
  const toggle = (key: CategoryKey) =>
    setPicked((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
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
    <Dialog
      open={open}
      onOpenChange={(o) => {
        setOpen(o);
        if (o) {
          start.reset();
          // Each opening starts from the defaults.
          setPicked(new Set());
          setMode(defaultMode);
        }
      }}
    >
      <DialogTrigger disabled={!v.canStart} className={buttonVariants({ variant: "outline", size: "sm" })}>
        Start scan
      </DialogTrigger>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>Start a security scan</DialogTitle>
          <DialogDescription>The scan reads the default branch and runs as a Job.</DialogDescription>
        </DialogHeader>
        <StartFacts s={s} />
        {scopeOn ? <StartScope s={s} picked={picked} toggle={toggle} mode={mode} setMode={setMode} /> : <p className="text-sm">{s.scopeOff}</p>}
        {start.isError && <ErrorBox error={start.error} />}
        <DialogFooter>
          <DialogClose className={buttonVariants({ variant: "outline" })}>Close</DialogClose>
          <Button type="button" disabled={start.isPending} onClick={submit}>
            Start scan
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

const groupClass = "mt-3 text-sm";
const optionClass = "flex items-center gap-2 py-0.5";

// StartScope is the categories to pick and the mode. None ticked is a full
// scan. Continue is offered only with a scan to continue from.
function StartScope({
  s,
  picked,
  toggle,
  mode,
  setMode,
}: {
  s: SecurityStartView;
  picked: ReadonlySet<CategoryKey>;
  toggle: (key: CategoryKey) => void;
  mode: SecurityMode;
  setMode: (mode: SecurityMode) => void;
}) {
  // With no scan to continue from (it can go away while the box is open),
  // Fresh is the mode shown and the one Start sends.
  const shown: SecurityMode = s.continueFrom === null ? "fresh" : mode;
  const group = (title: string, domain: boolean) => (
    <fieldset className={groupClass}>
      <legend className="font-medium">{title}</legend>
      {securityCategories
        .filter((c) => c.domain === domain)
        .map((c) => (
          <label key={c.key} className={optionClass}>
            <input type="checkbox" checked={picked.has(c.key)} onChange={() => toggle(c.key)} />
            {c.label}
          </label>
        ))}
    </fieldset>
  );
  return (
    <>
      <fieldset className={groupClass}>
        <legend className="font-medium">Categories</legend>
        <p className="text-muted-foreground">None ticked: a full scan.</p>
        {group("Core classes", false)}
        {group("Domains", true)}
      </fieldset>
      <fieldset className={groupClass}>
        <legend className="font-medium">Mode</legend>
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
    </>
  );
}

// StartFacts is what a scan would use and what the last one cost.
function StartFacts({ s }: { s: SecurityStartView }) {
  return (
    <ul className="text-sm">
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
  );
}
