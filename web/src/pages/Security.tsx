import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { Link, useSearchParams } from "react-router";

import { Button, buttonVariants } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";

import { api, paths, type SecurityScanView, type SecurityView } from "../api";
import { useWrite } from "../layout/write";
import { categoriesText } from "../securityCategories";
import { ErrorBox, Loading, Pill, count, duration, type Tone } from "../ui";
import SecurityFinding from "./SecurityFinding";
import SecurityFindings from "./SecurityFindings";
import SecurityScan from "./SecurityScan";
import SecurityScans from "./SecurityScans";
import StartScan from "./StartScan";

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
// start, and the page says so as a note, not an error. The finding, scan and
// Start scan pages are this tab with ?finding=, ?scan= or ?start=1 in the
// address.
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
  // The Start scan page comes after both: a finding or a scan wins over it.
  if (search.get("start") === "1") return <StartScan instance={instance} project={project} paused={paused} />;
  if (security.isPending) return <Loading />;
  if (security.isError) return <ErrorBox error={security.error} onRetry={() => void security.refetch()} />;
  const v = security.data;
  return <Summary v={v} instance={instance} project={project} paused={paused} queryKey={key} />;
}

function Summary({ v, instance, project, paused, queryKey }: { v: SecurityView; instance: string; project: string; paused: boolean; queryKey: unknown[] }) {
  const client = useQueryClient();
  const write = useWrite();
  const [search] = useSearchParams();
  // Start scan opens its own page: the tab with start=1, no scan or finding,
  // and the findings list's filters kept.
  const startParams = new URLSearchParams(search);
  startParams.delete("scan");
  startParams.delete("finding");
  startParams.set("tab", "security");
  startParams.set("start", "1");
  const startHref = `${paths.repo(instance, project)}?${startParams.toString()}`;
  // A cancel changes the scans list too.
  const refresh = () => {
    void client.invalidateQueries({ queryKey: ["security-scans", instance, project] });
    return client.invalidateQueries({ queryKey });
  };
  // A cancel that worked also changes the Security scans page and the
  // Overview's Recent security scans.
  const refreshAcross = () => {
    for (const k of ["security-scan-list", "overview"]) void client.invalidateQueries({ queryKey: [k] });
  };
  const cancel = useMutation({
    mutationFn: (id: string) => write("POST", paths.apiRepoSecurityScanCancel(instance, project, id), {}),
    onSuccess: refreshAcross,
    // A 409 means the scan ended meanwhile: the tab shows its end next.
    onSettled: refresh,
  });
  const ask = (scan: SecurityScanView) => {
    if (window.confirm(`Cancel scan ${scan.number}? The findings it has sent so far are kept.`)) cancel.mutate(scan.id);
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
              ) : v.canStart ? (
                <Link className={buttonVariants({ variant: "outline", size: "sm" })} to={startHref}>
                  Start scan
                </Link>
              ) : (
                <Button type="button" variant="outline" size="sm" disabled>
                  Start scan
                </Button>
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
