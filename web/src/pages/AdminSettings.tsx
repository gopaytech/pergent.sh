import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";

import { ChevronRight } from "lucide-react";

import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { NativeSelect } from "@/components/ui/native-select";
import { cn } from "@/lib/utils";

import {
  api,
  ApiError,
  paths,
  skillBudget,
  type ChainEntryView,
  type ChainRef,
  type ChainView,
  type CommentFooterView,
  type DefaultValues,
  type DefaultsView,
  type LibrarySkill,
  type RuleSet,
  type SecurityScansSwitchView,
  type SubstrateProblems,
  type SubstrateSave,
  type SubstrateView,
  type ModelAdminView,
  type ModelsAdminView,
  type TeamLimitView,
  type TeamView,
} from "../api";
import ChainEditor from "../ChainEditor";
import { modelHelp } from "../modelSummary";
import LimitField from "../LimitField";
import CommentLayoutEditor from "../CommentLayoutEditor";
import { FoldCard, openFoldOf } from "../Fold";
import { KnowledgeSources } from "../KnowledgeSources";
import { useWrite } from "../layout/write";
import RuleSetPicker from "../RuleSetPicker";
import MarkBanner, { markText } from "../MarkBanner";
import { AddModelForm, EditModelForm, keyLine, windowText } from "../ModelForms";
import { ModelTestButton } from "../ModelTest";
import { QuotaLine, parseQuota, quotaMax } from "../quota";
import SaveBar from "../SaveBar";
import SecurityScanCard from "../SecurityScanCard";
import SourceBadge from "../SourceBadge";
import { blockingHelp, blockingLabel, failureHelp, failureLabel, notUsedNote } from "../statusSettings";
import { ErrorBox, Loading, PageHeader, Switch, bytesText, noFill } from "../ui";
import { useUnsavedGuard } from "../unsaved";

// The looks this page repeats. A setting is a row: its name and help on
// the left, its control on the right. "set" and "name" mark them for the
// tests.
const setRow = "set grid grid-cols-1 items-center gap-4 border-b px-4 py-3.5 last:border-b-0 md:grid-cols-[1fr_280px]";
const setName = "name flex flex-wrap items-center gap-1.5 text-sm font-semibold";
const setHelp = "text-muted-foreground mt-0.5 text-sm";
// A line of text in a card, and the save bar at its foot.
const cardText = "text-muted-foreground px-4 py-3 text-sm";
// A card's line of help above its control.
const muted = "text-muted-foreground border-b px-4 py-3 text-sm";
const foot = "bg-muted/40 flex items-center justify-end gap-2 border-t px-4 py-3";
const hint = "text-muted-foreground text-sm";

// AdminSettings is the global settings, what an admin sets for the whole of
// pergent.sh: the settings a repository starts with until it sets its own,
// the comment footer, the models reviews run on, the knowledge base, and
// security scans. The cards come in the order every settings page uses.
export default function AdminSettings() {
  const defaults = useQuery({ queryKey: ["admin-defaults"], queryFn: () => api.get<DefaultsView>("/api/admin/defaults") });
  const footer = useQuery({ queryKey: ["admin-comment-footer"], queryFn: () => api.get<CommentFooterView>("/api/admin/comment-footer") });
  const models = useQuery({ queryKey: modelsKey, queryFn: () => api.get<ModelsAdminView>("/api/admin/models") });
  return (
    <div className="max-w-[1100px]">
      <PageHeader
        title="Global settings"
        description="What a repository starts with until it sets its own, the review comment's footer, the models reviews run on, and security scans."
      />
      {defaults.isPending && <Loading />}
      {defaults.isError && <ErrorBox error={defaults.error} />}
      {defaults.isSuccess && <Defaults v={defaults.data} />}
      {footer.isPending && <Loading />}
      {footer.isError && <ErrorBox error={footer.error} />}
      {footer.isSuccess && <CommentFooter v={footer.data} />}
      {models.isPending && <Loading />}
      {models.isError && <ErrorBox error={models.error} />}
      {models.isSuccess && <Models v={models.data} />}
      <FoldCard label="Knowledge base" title="Knowledge base">
        <div className="p-4">
          <KnowledgeSources scope="global" />
        </div>
      </FoldCard>
      <GlobalScan />
      <SubstrateCard />
    </div>
  );
}

// --- the comment footer ---

function CommentFooter({ v }: { v: CommentFooterView }) {
  const client = useQueryClient();
  const write = useWrite();
  const [text, setText] = useState(v.note);
  const [note, setNote] = useState("");
  const save = useMutation({
    mutationFn: (next: string) => write<CommentFooterView>("PUT", "/api/admin/comment-footer", { note: next }),
    onMutate: () => setNote(""),
    onSuccess: (saved) => {
      client.setQueryData(["admin-comment-footer"], saved);
      setText(saved.note);
      setNote("Comment footer saved.");
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate(text.trim());
  };
  return (
    <FoldCard label="Comment footer" title="Comment footer">
      <form aria-label="Comment footer" onSubmit={submit}>
        <div className="grid gap-2 p-4">
          <Label htmlFor="comment-footer-note">Text</Label>
          <Input
            id="comment-footer-note"
            type="text"
            {...noFill}
            placeholder={v.default}
            maxLength={200}
            value={text}
            onChange={(e) => setText(e.target.value)}
          />
          <div className={hint}>
            One line at the bottom of every review comment, from the next comment on. Markdown links work. An @ shows as plain text and
            notifies nobody. Empty uses the built-in text.
          </div>
          {save.isError && <ErrorBox error={save.error} />}
        </div>
        <div className={foot}>
          {note && (
            <span className="text-muted-foreground min-w-0 flex-1 text-sm" role="status">
              {note}
            </span>
          )}
          <Button type="submit" size="sm" disabled={save.isPending}>
            Save footer
          </Button>
        </div>
      </form>
    </FoldCard>
  );
}

// --- the Substrate card ---

const substrateKey = ["admin-substrate"];
// The most labels Substrate takes for a worker.
const maxWorkerLabels = 10;

// labelsText is the worker labels as the field shows them: one key=value per
// line, in name order.
const labelsText = (labels: Record<string, string>) =>
  Object.keys(labels)
    .sort()
    .map((k) => `${k}=${labels[k]}`)
    .join("\n");

// parseLabels reads the field. A blank line is skipped. A line that can't be
// read is named by its number, so the admin finds it before anything is sent.
function parseLabels(text: string): { labels: Record<string, string>; problems: string[] } {
  const seen = new Map<string, string>();
  const problems: string[] = [];
  text.split("\n").forEach((raw, i) => {
    if (raw.trim() === "") return;
    const at = raw.indexOf("=");
    if (at < 0) {
      problems.push(`Line ${i + 1} has no =. Write it as key=value.`);
      return;
    }
    const key = raw.slice(0, at).trim();
    if (key === "") {
      problems.push(`Line ${i + 1} has no name before the =.`);
      return;
    }
    if (seen.has(key)) {
      problems.push(`Line ${i + 1} names ${key} twice.`);
      return;
    }
    seen.set(key, raw.slice(at + 1).trim());
  });
  if (problems.length === 0 && seen.size > maxWorkerLabels) problems.push(`Use at most ${maxWorkerLabels} labels. There are ${seen.size}.`);
  return { labels: Object.fromEntries(seen), problems };
}

// problemsOf is the list a refused save carries, or null for any other error.
function problemsOf(err: unknown): SubstrateProblems | null {
  if (!(err instanceof ApiError)) return null;
  const b = err.body as Partial<SubstrateProblems> | undefined;
  if (!b || !Array.isArray(b.problems) || b.problems.length === 0) return null;
  return { error: err.message, problems: b.problems.filter((p): p is string => typeof p === "string") };
}

// SubstrateFields are the fields of the card the admin edits, as stored.
type SubstrateFields = Pick<SubstrateView, "enabled" | "address" | "atespace" | "callbackUrl" | "workerLabels">;
const fieldsOf = (v: SubstrateView): SubstrateFields => ({
  enabled: v.enabled,
  address: v.address,
  atespace: v.atespace,
  callbackUrl: v.callbackUrl,
  workerLabels: v.workerLabels,
});
const fieldsKey = (v: SubstrateView) => JSON.stringify(fieldsOf(v), (_k, x: unknown) => (x && typeof x === "object" && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort()) : x));

// SubstrateCard reads the card. It opens when the switch is on and the server
// finds something broken, so the list is not hidden in a folded card.
function SubstrateCard() {
  const sub = useQuery({ queryKey: substrateKey, queryFn: () => api.get<SubstrateView>("/api/admin/substrate") });
  return (
    <FoldCard label="Substrate" title="Substrate" openWhen={sub.data !== undefined && sub.data.enabled && sub.data.problems.length > 0}>
      {sub.isPending && <Loading />}
      {sub.isError && (
        <div className="border-b px-4 py-3">
          <ErrorBox error={sub.error} onRetry={() => void sub.refetch()} />
        </div>
      )}
      {sub.data && <SubstrateForm v={sub.data} />}
    </FoldCard>
  );
}

// SubstrateForm is the card. The atespace and the switch are in plain view;
// the address, the callback URL and the worker labels are under Advanced, and
// an empty one means the default. One save holds all of it. The save with the
// switch on is checked by the server as the switch is, and a refused save
// lists every problem. A save with the switch off lists field problems only,
// so after any save the card is read again.
//
// The form never remounts. base is what the fields started from, or last took
// from the server. A clean form takes newer stored values in place; a form with
// edits keeps them and says that the stored values changed.
function SubstrateForm({ v }: { v: SubstrateView }) {
  const client = useQueryClient();
  const write = useWrite();
  const id = useId();
  const labelsField = useRef<HTMLTextAreaElement>(null);
  const [base, setBase] = useState(v);
  const [enabled, setEnabled] = useState(v.enabled);
  const [atespace, setAtespace] = useState(v.atespace);
  const [address, setAddress] = useState(v.address);
  const [callbackUrl, setCallbackUrl] = useState(v.callbackUrl);
  const [labels, setLabels] = useState(labelsText(v.workerLabels));
  const [open, setOpen] = useState(false);
  const [note, setNote] = useState("");
  const [labelProblems, setLabelProblems] = useState<string[]>([]);
  // The labels field is hidden until Advanced is open: focus it once that shows.
  const [focusLabels, setFocusLabels] = useState(0);
  useEffect(() => {
    if (focusLabels > 0) labelsField.current?.focus();
  }, [focusLabels]);
  // take puts a stored card into the fields.
  const take = (x: SubstrateView) => {
    setBase(x);
    setEnabled(x.enabled);
    setAtespace(x.atespace);
    setAddress(x.address);
    setCallbackUrl(x.callbackUrl);
    setLabels(labelsText(x.workerLabels));
  };
  // The form differs from what it started from.
  const changed =
    enabled !== base.enabled ||
    atespace.trim() !== base.atespace ||
    address.trim() !== base.address ||
    callbackUrl.trim() !== base.callbackUrl ||
    labels.trim() !== labelsText(base.workerLabels);
  const storedKey = fieldsKey(v);
  const newer = storedKey !== fieldsKey(base);
  // The form shows what the server holds now (a save that was stored but whose
  // answer failed ends like this).
  const showsStored =
    enabled === v.enabled &&
    atespace.trim() === v.atespace &&
    address.trim() === v.address &&
    callbackUrl.trim() === v.callbackUrl &&
    labels.trim() === labelsText(v.workerLabels);
  useEffect(() => {
    // The newest stored card, not a render's old one: a save just wrote it.
    if (newer && (!changed || showsStored)) take(client.getQueryData<SubstrateView>(substrateKey) ?? v);
    // take only sets state.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [changed, newer, showsStored, storedKey]);
  const stale = changed && newer && !showsStored;
  const save = useMutation({
    mutationFn: (body: SubstrateSave) => write<SubstrateView>("PUT", "/api/admin/substrate", body),
    onSuccess: (saved) => {
      // The answer is the stored card: show it now, in place, and read it again
      // below (a save with the switch off lists field problems only).
      client.setQueryData(substrateKey, saved);
      take(saved);
      setNote(saved.enabled ? "Saved. Substrate is on." : "Saved. Substrate is off.");
    },
    onError: (err) => {
      // A value under Advanced is easy to miss: show it when a save is refused.
      if (problemsOf(err) !== null && (address.trim() !== "" || callbackUrl.trim() !== "" || labels.trim() !== "")) setOpen(true);
    },
    // Also after a failure: a network error can come after the server stored it.
    onSettled: () => void client.invalidateQueries({ queryKey: substrateKey }),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setNote("");
    save.reset();
    const parsed = parseLabels(labels);
    setLabelProblems(parsed.problems);
    if (parsed.problems.length > 0) {
      setOpen(true);
      setFocusLabels((n) => n + 1);
      return;
    }
    // The stored switch decides, not the one the form started with.
    if (v.enabled && !enabled && !window.confirm("Repositories set to Substrate will run as Jobs until you turn this back on.")) {
      setEnabled(v.enabled);
      return;
    }
    save.mutate({ enabled, atespace: atespace.trim(), address: address.trim(), callbackUrl: callbackUrl.trim(), workerLabels: parsed.labels });
  };
  const refused = save.isError ? problemsOf(save.error) : null;
  // The card is on and the server finds something broken now. It is a notice
  // of the page, not an alert: it is not announced again at each read.
  const broken = v.enabled && v.problems.length > 0;
  return (
    <form aria-label="Substrate" onSubmit={submit}>
      {broken && (
        <Alert variant="warn" role={undefined} className="rounded-none border-x-0 border-t-0">
          <div>
            <div>Substrate is on, but these problems need a fix:</div>
            <ul className="m-0 mt-1 list-disc pl-5">
              {v.problems.map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
          </div>
        </Alert>
      )}
      <div className={muted}>
        Run reviews and scans on Agent Substrate instead of Jobs. Set the atespace pergent.sh runs in and turn it on. Then set Run on to
        Substrate in the settings of each repository that should use it. A run that has started finishes where it started.
      </div>
      <div className="grid gap-2 border-b p-4">
        <Label htmlFor={`${id}-atespace`}>Atespace</Label>
        <Input
          id={`${id}-atespace`}
          type="text"
          {...noFill}
          spellCheck={false}
          readOnly={save.isPending}
          aria-describedby={`${id}-atespace-hint`}
          value={atespace}
          onChange={(e) => setAtespace(e.target.value)}
        />
        <div className={hint} id={`${id}-atespace-hint`}>
          The atespace pergent.sh is an editor of. Use one pergent.sh for each atespace: pergent.sh deletes its own old runs there.
        </div>
      </div>
      <div className={setRow}>
        <div>
          <div className={setName}>Turn on Substrate</div>
          <div className={setHelp}>Repositories can run on Substrate only while this is on. Turn it off and they run as Jobs.</div>
        </div>
        <div className="flex items-center gap-3">
          <Switch label="Turn on Substrate" checked={enabled} disabled={save.isPending} onChange={setEnabled} />
        </div>
      </div>
      <div className="border-b px-4 py-3">
        <button
          type="button"
          className="focus-visible:ring-ring/50 flex cursor-pointer items-center gap-2 rounded-md text-sm font-semibold outline-none focus-visible:ring-[3px]"
          aria-expanded={open}
          aria-controls={`${id}-advanced`}
          onClick={() => setOpen(!open)}
        >
          <ChevronRight className={cn("text-muted-foreground size-4 shrink-0 transition-transform", open && "rotate-90")} aria-hidden="true" />
          Advanced
        </button>
        <div id={`${id}-advanced`} hidden={!open} className="mt-3 grid gap-4">
          <div className="grid gap-2">
            <Label htmlFor={`${id}-address`}>Address</Label>
            <Input
              id={`${id}-address`}
              type="text"
              {...noFill}
              spellCheck={false}
              placeholder={v.defaultAddress}
              readOnly={save.isPending}
              aria-describedby={`${id}-address-hint`}
              value={address}
              onChange={(e) => setAddress(e.target.value)}
            />
            <div className={hint} id={`${id}-address-hint`}>
              Where the Substrate API is, as host:port. Empty uses {v.defaultAddress}.
            </div>
          </div>
          <div className="grid gap-2">
            <Label htmlFor={`${id}-callback`}>Callback URL</Label>
            <Input
              id={`${id}-callback`}
              type="text"
              {...noFill}
              spellCheck={false}
              placeholder={v.defaultCallbackUrl || "The callback_url setting"}
              readOnly={save.isPending}
              aria-describedby={`${id}-callback-hint`}
              value={callbackUrl}
              onChange={(e) => setCallbackUrl(e.target.value)}
            />
            <div className={hint} id={`${id}-callback-hint`}>
              The URL a run calls to reach pergent.sh. Empty uses {v.defaultCallbackUrl || "the callback_url setting"}.
            </div>
          </div>
          <div className="grid gap-2">
            <Label htmlFor={`${id}-labels`}>Worker labels</Label>
            <Textarea
              id={`${id}-labels`}
              ref={labelsField}
              rows={3}
              spellCheck={false}
              placeholder="pool=fast"
              readOnly={save.isPending}
              aria-invalid={labelProblems.length > 0}
              aria-describedby={`${id}-labels-hint${labelProblems.length > 0 ? ` ${id}-labels-problems` : ""}`}
              value={labels}
              onChange={(e) => setLabels(e.target.value)}
            />
            <div className={hint} id={`${id}-labels-hint`}>
              One label on each line, as key=value. Use at most {maxWorkerLabels}. Empty lets a run use any worker.
            </div>
            {labelProblems.length > 0 && (
              <ul className="text-bad m-0 list-none p-0 text-sm" id={`${id}-labels-problems`}>
                {labelProblems.map((p) => (
                  <li key={p}>{p}</li>
                ))}
              </ul>
            )}
          </div>
        </div>
      </div>
      <div className="grid gap-1 border-b px-4 py-3 text-sm">
        <div className="font-semibold">Jobs namespace</div>
        <div>
          <code>{v.jobsNamespace}</code>
        </div>
        <div className={hint}>Read-only. Runs on Substrate use this namespace. Let the atespace use it.</div>
      </div>
      {stale && (
        <Alert variant="warn" role={undefined} className="rounded-none border-x-0 border-t-0">
          <div className="flex flex-wrap items-center gap-3">
            <span>These settings changed while you were editing. Saving replaces them with what you see here.</span>
            <Button type="button" variant="outline" size="sm" className="text-foreground" onClick={() => {
                take(v);
                setLabelProblems([]);
                save.reset();
              }}>
              Use the saved values
            </Button>
          </div>
        </Alert>
      )}
      {refused && (
        <div className="border-b p-4">
          <Alert variant="destructive" className="error">
            <div>
              <div>{refused.error}</div>
              <ul className="m-0 mt-1 list-disc pl-5">
                {refused.problems.map((p) => (
                  <li key={p}>{p}</li>
                ))}
              </ul>
            </div>
          </Alert>
        </div>
      )}
      {save.isError && !refused && (
        <div className="border-b p-4">
          <ErrorBox error={save.error} />
        </div>
      )}
      <div className={foot}>
        {note && (
          <span className="text-muted-foreground min-w-0 flex-1 text-sm" role="status">
            {note}
          </span>
        )}
        <Button type="submit" size="sm" disabled={save.isPending}>
          Save Substrate
        </Button>
      </div>
    </form>
  );
}

// --- the security scan card ---

const scansKey = ["admin-security-scans"];

// GlobalScan is the global Security scan card: the switch that lets scans
// start, how many run at the same time, then the scan models.
function GlobalScan() {
  const scans = useQuery({ queryKey: scansKey, queryFn: () => api.get<SecurityScansSwitchView>("/api/admin/security-scans") });
  return (
    <SecurityScanCard
      path={paths.apiAdminSecurityChain()}
      queryKey={scanKey}
      invalidate={[scanKey, modelsKey, ["security-chain"], ["team-security-chain"], ["security"]]}
      afterClear="Scans then use the review models."
      before={
        <>
          {scans.isPending && <Loading />}
          {scans.isError && (
            <div className="border-b px-4 py-3">
              <ErrorBox error={scans.error} onRetry={() => void scans.refetch()} />
            </div>
          )}
          {scans.isSuccess && (
            <>
              <ScanSwitch v={scans.data} />
              <ScanLimit v={scans.data} />
            </>
          )}
        </>
      }
    />
  );
}

// ScanSwitch is the Allow scans row. A click saves at once. Turning scans
// off asks first, because it fails the queued scans; turning them on does
// not ask.
function ScanSwitch({ v }: { v: SecurityScansSwitchView }) {
  const client = useQueryClient();
  const write = useWrite();
  const [note, setNote] = useState("");
  const save = useMutation({
    mutationFn: (next: boolean) => write<SecurityScansSwitchView>("PUT", "/api/admin/security-scans", { enabled: next }),
    onMutate: () => setNote(""),
    onSuccess: (saved) => {
      client.setQueryData(scansKey, saved);
      setNote(saved.enabled ? "Scans are on." : "Scans are off.");
    },
  });
  const change = (next: boolean) => {
    if (!next && !window.confirm("Turn off security scans? This fails the queued scans. Running scans finish.")) return;
    save.mutate(next);
  };
  // While a save runs, the switch shows the value it sends.
  const on = save.isPending && save.variables !== undefined ? save.variables : v.enabled;
  return (
    <div className="border-b">
      <div className={setRow}>
        <div>
          <div className={setName}>Allow scans</div>
          <div className={setHelp}>Let maintainers and admins start security scans. Turning this off fails the queued scans; running scans finish.</div>
        </div>
        <div className="flex items-center gap-3">
          <Switch label="Allow scans" checked={on} disabled={save.isPending} onChange={change} />
          {note && (
            <span className="text-muted-foreground text-sm" role="status">
              {note}
            </span>
          )}
        </div>
      </div>
      {save.isError && (
        <div className="px-4 pb-3">
          <ErrorBox error={save.error} />
        </div>
      )}
    </div>
  );
}

// The most scans an admin can let run at the same time, as the server checks.
const maxScans = 20;
const scanLimitName = "Scans at the same time";

// ScanLimit is the Scans at the same time row. Like the switch, a choice saves
// at once. null goes back to the config file's value.
function ScanLimit({ v }: { v: SecurityScansSwitchView }) {
  const client = useQueryClient();
  const write = useWrite();
  const [note, setNote] = useState("");
  const save = useMutation({
    mutationFn: (next: number | null) => write<SecurityScansSwitchView>("PUT", "/api/admin/security-scans/limit", { maxRunning: next }),
    onMutate: () => setNote(""),
    onSuccess: (saved) => {
      client.setQueryData(scansKey, saved);
      setNote("Saved.");
    },
  });
  // While a save runs, the select shows the value it sends.
  const shown = save.isPending && save.variables !== undefined ? (save.variables ?? v.configMaxRunning) : v.maxRunning;
  return (
    <div className="border-b">
      <Setting
        name={scanLimitName}
        here={v.maxRunningSet}
        help="How many repositories can be scanned at once. The rest wait in the queue. Each scan needs its own CPU and memory in the cluster."
        says={
          v.maxRunningSet && <ConfigSays field={scanLimitName} shown={String(v.configMaxRunning)} disabled={save.isPending} onUse={() => save.mutate(null)} />
        }
      >
        <NativeSelect aria-label={scanLimitName} value={String(shown)} disabled={save.isPending} onChange={(e) => save.mutate(Number(e.target.value))}>
          {Array.from({ length: maxScans }, (_, i) => String(i + 1)).map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </NativeSelect>
        {note && (
          <span className="text-muted-foreground text-sm" role="status">
            {note}
          </span>
        )}
      </Setting>
      {save.isError && (
        <div className="px-4 pb-3">
          <ErrorBox error={save.error} />
        </div>
      )}
    </div>
  );
}

// --- the repository settings, at the global level ---

// The label the status select shows for a value.
const statusText = (v: string) => (v === "failed" ? "failed (blocks merge)" : v);
const onOff = (on: boolean) => (on ? "on" : "off");
// A cap of 0 would be the built-in one; the form shows it empty.
const capText = (n: number) => (n > 0 ? String(n) : "built-in");
const capValue = (n: number) => (n > 0 ? String(n) : "");

// pinnedLayout is the layout saved here, or null while the built-in one applies.
const pinnedLayout = (v: DefaultsView) => (v.pinned.commentLayout === true ? v.commentLayout : null);

// Draft is the form as typed: the numbers as text, the layout null while it
// is the built-in one.
type Draft = {
  approve: boolean;
  reviewDrafts: boolean;
  inlineFindings: boolean;
  commandsAuthorAndMaintainersOnly: boolean;
  incrementalReviews: boolean;
  learnFromDismissals: boolean;
  quietReviews: boolean;
  linkedReposEnabled: boolean;
  commentLayout: string[] | null;
  failureStatus: string;
  blockingStatus: string;
  jobTimeoutSeconds: string;
  maxTurns: string;
  jobMemory: string;
  rerunLimitPerMR: string;
  rerunLimitPerRepo: string;
  skills: string[];
  ruleSets: string[];
};

const draftOf = (v: DefaultsView): Draft => ({
  approve: v.approve,
  reviewDrafts: v.reviewDrafts,
  inlineFindings: v.inlineFindings,
  commandsAuthorAndMaintainersOnly: v.commandsAuthorAndMaintainersOnly,
  incrementalReviews: v.incrementalReviews,
  learnFromDismissals: v.learnFromDismissals,
  quietReviews: v.quietReviews,
  linkedReposEnabled: v.linkedReposEnabled,
  commentLayout: pinnedLayout(v),
  failureStatus: v.failureStatus,
  blockingStatus: v.blockingStatus,
  jobTimeoutSeconds: String(v.jobTimeoutSeconds),
  maxTurns: String(v.maxTurns),
  jobMemory: v.jobMemory,
  // A cap of 0 is the built-in one: the field shows it empty.
  rerunLimitPerMR: capValue(v.rerunLimitPerMR),
  rerunLimitPerRepo: capValue(v.rerunLimitPerRepo),
  skills: v.skills,
  ruleSets: v.ruleSets ?? [],
});

// draftText is a draft to compare: the order skills were ticked in does not
// count, and a layout equal to the config's is the built-in one, as the save
// sends it.
const draftText = (d: Draft, cfg: DefaultValues) =>
  JSON.stringify({
    ...d,
    skills: [...d.skills].sort(),
    commentLayout: d.commentLayout !== null && d.commentLayout.join() === cfg.commentLayout.join() ? null : d.commentLayout,
  });

const timeoutProblem = "The timeout is a whole number of seconds, from 60 to 7200.";
const stepsProblem = "Max steps is a whole number from 5 to 200.";
const capProblem = "The re-run caps are whole numbers from 1 to 1000.";

// Defaults is the repository settings every repository starts with until it
// sets its own, drawn as the repository page's cards in one form, with one
// save bar. A new answer from the server starts the form again from it, once
// nothing is left unsaved; every save does too, even when the answer is the
// same as before.
function Defaults({ v }: { v: DefaultsView }) {
  const client = useQueryClient();
  const write = useWrite();
  const [note, setNote] = useState("");
  const [dirty, setDirty] = useState(false);
  useUnsavedGuard(dirty);
  const savedKey = JSON.stringify(v);
  const [formKey, setFormKey] = useState(savedKey);
  // saves counts the saves, so each one starts the form again: an answer
  // equal to the last one leaves formKey as it was.
  const [saves, setSaves] = useState(0);
  const formRef = useRef<HTMLFormElement>(null);
  // find is a field of this form by its label; the page's other cards may
  // use the same label.
  const find = (field: string) => formRef.current?.querySelector<HTMLElement>(`[aria-label="${field}"]`) ?? null;
  useEffect(() => {
    if (!dirty) setFormKey(savedKey);
  }, [savedKey, dirty]);
  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) => write<DefaultsView>("PUT", "/api/admin/defaults", body),
    onMutate: () => setNote(""),
    onSuccess: (saved) => {
      client.setQueryData(["admin-defaults"], saved);
      // Saved: the form starts again from the answer.
      setDirty(false);
      setFormKey(JSON.stringify(saved));
      setSaves((n) => n + 1);
      // The library's global marks and the repository pages' global list
      // come from /api/skills, and the rule library's from /api/rule-sets.
      client.invalidateQueries({ queryKey: ["skills"] });
      client.invalidateQueries({ queryKey: ["rule-sets"] });
      setNote("Saved.");
    },
  });
  return (
    // Save is the save bar's button: Enter in a field saves nothing.
    <form ref={formRef} aria-label="Global settings form" noValidate onSubmit={(e) => e.preventDefault()}>
      <DefaultsForm
        key={`${saves}:${formKey}`}
        v={v}
        busy={save.isPending}
        find={find}
        onDirty={setDirty}
        onSave={(body) => save.mutate(body)}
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
    </form>
  );
}

function DefaultsForm({
  v,
  busy,
  find,
  onDirty,
  onSave,
}: {
  v: DefaultsView;
  busy: boolean;
  // find is a field of the form by its label.
  find: (field: string) => HTMLElement | null;
  // onDirty hears whether the draft differs from what is saved.
  onDirty: (dirty: boolean) => void;
  onSave: (body: Record<string, unknown>) => void;
}) {
  const cfg = v.config;
  const pinned = (key: keyof DefaultValues) => v.pinned[key] === true;
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  const ruleLibrary = useQuery({ queryKey: ["rule-sets"], queryFn: () => api.get<RuleSet[]>("/api/rule-sets") });
  const initial = draftOf(v);
  const [d, setD] = useState<Draft>(initial);
  const [problem, setProblem] = useState("");
  // A change clears the last refusal: it was about the draft before it.
  const set = <K extends keyof Draft>(k: K, value: Draft[K]) => {
    setProblem("");
    setD((old) => ({ ...old, [k]: value }));
  };
  const dirty = draftText(d, cfg) !== draftText(initial, cfg);
  useEffect(() => onDirty(dirty), [dirty, onDirty]);

  // refuse says why the draft can't be saved, and takes the person to the
  // field it is about: the save bar is far from most of them.
  const refuse = (text: string, field: string) => {
    setProblem(text);
    const el = find(field);
    const show = () => {
      el?.scrollIntoView?.({ block: "center" });
      el?.focus();
    };
    // A field in a folded card is hidden: open the card, then show the field
    // once it is drawn.
    if (openFoldOf(el)) setTimeout(show, 0);
    else show();
  };

  const submit = () => {
    const t = d.jobTimeoutSeconds.trim();
    // A timeout equal to the config's is sent as null, so the config owns its range.
    if (!/^\d+$/.test(t) || (Number(t) !== cfg.jobTimeoutSeconds && (Number(t) < 60 || Number(t) > 7200))) {
      refuse(timeoutProblem, "Timeout (seconds)");
      return;
    }
    const s = d.maxTurns.trim();
    if (!/^\d+$/.test(s) || Number(s) < 5 || Number(s) > 200) {
      refuse(stepsProblem, "Max steps");
      return;
    }
    // A cap is a whole number from 1 to 1000; empty is the built-in one.
    const caps = [d.rerunLimitPerMR, d.rerunLimitPerRepo].map((c) => c.trim());
    const badCap = caps.findIndex((c) => c !== "" && (!/^\d+$/.test(c) || Number(c) < 1 || Number(c) > 1000));
    if (badCap >= 0) {
      refuse(capProblem, badCap === 0 ? "Re-run cap per MR/PR (per day)" : "Re-run cap per repository (per day)");
      return;
    }
    setProblem("");
    // The PUT replaces every value. A value equal to the config's is sent
    // as null, so it keeps following the config; so is an empty cap or
    // memory.
    const orNull = <T,>(value: T, fromConfig: T) => (value === fromConfig ? null : value);
    const cap = (text: string, fromConfig: number) => (text === "" ? null : orNull(Number(text), fromConfig));
    onSave({
      approve: orNull(d.approve, cfg.approve),
      reviewDrafts: orNull(d.reviewDrafts, cfg.reviewDrafts),
      inlineFindings: orNull(d.inlineFindings, cfg.inlineFindings),
      commandsAuthorAndMaintainersOnly: orNull(d.commandsAuthorAndMaintainersOnly, cfg.commandsAuthorAndMaintainersOnly),
      incrementalReviews: orNull(d.incrementalReviews, cfg.incrementalReviews),
      learnFromDismissals: orNull(d.learnFromDismissals, cfg.learnFromDismissals),
      quietReviews: orNull(d.quietReviews, cfg.quietReviews),
      linkedReposEnabled: orNull(d.linkedReposEnabled, cfg.linkedReposEnabled),
      commentLayout: d.commentLayout === null || d.commentLayout.join() === cfg.commentLayout.join() ? null : d.commentLayout,
      failureStatus: orNull(d.failureStatus, cfg.failureStatus),
      blockingStatus: orNull(d.blockingStatus, cfg.blockingStatus),
      jobTimeoutSeconds: orNull(Number(t), cfg.jobTimeoutSeconds),
      maxTurns: orNull(Number(s), cfg.maxTurns),
      jobMemory: d.jobMemory.trim() === "" ? null : orNull(d.jobMemory.trim(), cfg.jobMemory),
      rerunLimitPerMR: cap(caps[0], cfg.rerunLimitPerMR),
      rerunLimitPerRepo: cap(caps[1], cfg.rerunLimitPerRepo),
      // Left out when the library couldn't be read, the stored list is kept.
      ...(library.isSuccess ? { skills: library.data.map((x) => x.name).filter((n) => d.skills.includes(n)) } : {}),
      // Left out when the rule library couldn't be read, the stored list is
      // kept. A name no longer in the library is dropped, as for skills.
      ...(ruleLibrary.isSuccess ? { ruleSets: d.ruleSets.filter((n) => ruleLibrary.data.some((x) => x.name === n)) } : {}),
    });
  };

  // says ends the help of a value saved here: what the config file gives,
  // and a button that puts the field back on it. A value that follows the
  // config file needs neither: its badge says so.
  const says = (key: keyof DefaultValues, field: string, shown: string, use: () => void) =>
    pinned(key) && <ConfigSays field={field} shown={shown} disabled={busy} onUse={use} />;

  return (
    <>
      <FoldCard label="Reviews" title="Reviews" defaultOpen>
        <Setting
          name="Approve clean reviews"
          here={pinned("approve")}
          help="When off, pergent still reviews and comments but never approves."
          says={says("approve", "Approve clean reviews", onOff(cfg.approve), () => set("approve", cfg.approve))}
        >
          <Switch label="Approve clean reviews" checked={d.approve} disabled={busy} onChange={(x) => set("approve", x)} />
        </Setting>
        <Setting
          name={blockingLabel}
          here={pinned("blockingStatus")}
          help={blockingHelp}
          says={says("blockingStatus", blockingLabel, statusText(cfg.blockingStatus), () => set("blockingStatus", cfg.blockingStatus))}
        >
          <NativeSelect aria-label={blockingLabel} value={d.blockingStatus} disabled={busy} onChange={(e) => set("blockingStatus", e.target.value)}>
            <option value="failed">failed (blocks merge)</option>
            <option value="neutral">neutral</option>
          </NativeSelect>
        </Setting>
        <Setting
          name={failureLabel}
          here={pinned("failureStatus")}
          help={failureHelp}
          says={says("failureStatus", failureLabel, statusText(cfg.failureStatus), () => set("failureStatus", cfg.failureStatus))}
        >
          <NativeSelect aria-label={failureLabel} value={d.failureStatus} disabled={busy} onChange={(e) => set("failureStatus", e.target.value)}>
            <option value="failed">failed (blocks merge)</option>
            <option value="neutral">neutral</option>
          </NativeSelect>
          {d.blockingStatus === "neutral" && <div className="text-muted-foreground text-xs">{notUsedNote}</div>}
        </Setting>
        <Setting
          name="Review drafts"
          here={pinned("reviewDrafts")}
          help="When off, a draft isn't reviewed until it is marked ready."
          says={says("reviewDrafts", "Review drafts", onOff(cfg.reviewDrafts), () => set("reviewDrafts", cfg.reviewDrafts))}
        >
          <Switch label="Review drafts" checked={d.reviewDrafts} disabled={busy} onChange={(x) => set("reviewDrafts", x)} />
        </Setting>
        <Setting
          name="Inline findings"
          here={pinned("inlineFindings")}
          help="Post each finding as a comment on its lines, with a one-click fix when it is small. Off keeps every finding in the review comment."
          says={says("inlineFindings", "Inline findings", onOff(cfg.inlineFindings), () => set("inlineFindings", cfg.inlineFindings))}
        >
          <Switch label="Inline findings" checked={d.inlineFindings} disabled={busy} onChange={(x) => set("inlineFindings", x)} />
        </Setting>
        <Setting
          name="Only the author and maintainers use commands"
          here={pinned("commandsAuthorAndMaintainersOnly")}
          help="When on, only the author of a change and the repository's maintainers and owners can use pergent commands on it. When off, anyone with write access can."
          says={says("commandsAuthorAndMaintainersOnly", "Only the author and maintainers use commands", onOff(cfg.commandsAuthorAndMaintainersOnly), () =>
            set("commandsAuthorAndMaintainersOnly", cfg.commandsAuthorAndMaintainersOnly),
          )}
        >
          <Switch
            label="Only the author and maintainers use commands"
            checked={d.commandsAuthorAndMaintainersOnly}
            disabled={busy}
            onChange={(x) => set("commandsAuthorAndMaintainersOnly", x)}
          />
        </Setting>
        <Setting
          name="Incremental reviews"
          here={pinned("incrementalReviews")}
          help="After a push, review only the files changed since the last review."
          says={says("incrementalReviews", "Incremental reviews", onOff(cfg.incrementalReviews), () => set("incrementalReviews", cfg.incrementalReviews))}
        >
          <Switch label="Incremental reviews" checked={d.incrementalReviews} disabled={busy} onChange={(x) => set("incrementalReviews", x)} />
        </Setting>
        <Setting
          name="Learn from dismissals"
          here={pinned("learnFromDismissals")}
          help="Later reviews are told what people with write access rejected, and why."
          says={says("learnFromDismissals", "Learn from dismissals", onOff(cfg.learnFromDismissals), () => set("learnFromDismissals", cfg.learnFromDismissals))}
        >
          <Switch label="Learn from dismissals" checked={d.learnFromDismissals} disabled={busy} onChange={(x) => set("learnFromDismissals", x)} />
        </Setting>
        <Setting
          name="Quiet reviews"
          here={pinned("quietReviews")}
          help="Fewer nitpicks, no suggestion threads and a shorter comment. Blocking findings, failures and approval stay the same."
          says={says("quietReviews", "Quiet reviews", onOff(cfg.quietReviews), () => set("quietReviews", cfg.quietReviews))}
        >
          <Switch label="Quiet reviews" checked={d.quietReviews} disabled={busy} onChange={(x) => set("quietReviews", x)} />
        </Setting>
      </FoldCard>

      <FoldCard
        label="Linked repositories"
        title={
          <>
            Linked repositories <ConfigBadge here={pinned("linkedReposEnabled")} />
          </>
        }
      >
        <div className={setRow}>
          <div className={setHelp}>
            When on, a repository that does not set it checks a change against its linked repositories, to find callers the change
            breaks. The links themselves are set on each repository&apos;s page, by an admin.
            {says("linkedReposEnabled", "Linked repositories", onOff(cfg.linkedReposEnabled), () => set("linkedReposEnabled", cfg.linkedReposEnabled))}
          </div>
          <div>
            <Switch label="Linked repositories" checked={d.linkedReposEnabled} disabled={busy} onChange={(x) => set("linkedReposEnabled", x)} />
          </div>
        </div>
      </FoldCard>

      <FoldCard
        label="Comment layout"
        title={
          <>
            Comment layout <ConfigBadge here={pinned("commentLayout")} />
          </>
        }
      >
        <div className={muted}>
          The blocks of the review comment, in order. A block that is not shown is left out. Quiet reviews and the size limit can
          still cut what a block shows.
        </div>
        <CommentLayoutEditor value={d.commentLayout} defaults={cfg.commentLayout} disabled={busy} onChange={(x) => set("commentLayout", x)} />
      </FoldCard>

      <FoldCard label="Skills" title="Skills">
        <div className={muted}>
          The library skills a repository reviews when it doesn&apos;t choose its own. A review takes at most {bytesText(skillBudget)}{" "}
          of library skill text.
        </div>
        {library.isPending && <Loading />}
        {library.isError && <ErrorBox error={library.error} />}
        {library.isSuccess && (
          <SkillPicker
            library={library.data}
            // Stored names the library no longer has (a delete is refused
            // while one is in use, but the list may predate that).
            missing={v.skills.filter((n) => !library.data.some((x) => x.name === n))}
            selected={d.skills}
            disabled={busy}
            onChange={(x) => set("skills", x)}
          />
        )}
      </FoldCard>

      <FoldCard label="Rule sets" title="Rule sets">
        <div className={muted}>
          The rule sets of a repository that doesn&apos;t choose its own, in match order. The first entry that matches a file gives it
          its rule.
        </div>
        {ruleLibrary.isPending && <Loading />}
        {ruleLibrary.isError && <ErrorBox error={ruleLibrary.error} />}
        {ruleLibrary.isSuccess && (
          <RuleSetPicker label="Global rule sets" library={ruleLibrary.data} selected={d.ruleSets} disabled={busy} onChange={(x) => set("ruleSets", x)} />
        )}
      </FoldCard>

      <FoldCard label="Review Job" title="Review Job">
        <Setting
          name="Timeout (seconds)"
          here={pinned("jobTimeoutSeconds")}
          help="How long one review may run, 60 to 7200."
          says={says("jobTimeoutSeconds", "Timeout (seconds)", String(cfg.jobTimeoutSeconds), () => set("jobTimeoutSeconds", String(cfg.jobTimeoutSeconds)))}
        >
          <Input
            type="text"
            inputMode="numeric"
            aria-label="Timeout (seconds)"
            value={d.jobTimeoutSeconds}
            disabled={busy}
            onChange={(e) => set("jobTimeoutSeconds", e.target.value)}
          />
        </Setting>
        <Setting
          name="Max steps"
          here={pinned("maxTurns")}
          help="Steps each review run may take before pergent stops it; each step can call several tools."
          says={says("maxTurns", "Max steps", String(cfg.maxTurns), () => set("maxTurns", String(cfg.maxTurns)))}
        >
          <Input type="text" inputMode="numeric" aria-label="Max steps" value={d.maxTurns} disabled={busy} onChange={(e) => set("maxTurns", e.target.value)} />
        </Setting>
        <Setting
          name="Memory limit"
          here={pinned("jobMemory")}
          help="Raise it if reviews run out of memory, for example 6Gi. Empty: the config file value."
          says={says("jobMemory", "Memory limit", cfg.jobMemory === "" ? "none" : cfg.jobMemory, () => set("jobMemory", cfg.jobMemory))}
        >
          <Input
            type="text"
            aria-label="Memory limit"
            placeholder="none"
            value={d.jobMemory}
            disabled={busy}
            onChange={(e) => set("jobMemory", e.target.value)}
          />
        </Setting>
        <Setting
          name="Re-run cap per MR/PR"
          here={pinned("rerunLimitPerMR")}
          help="The most re-runs (buttons and comments) of one merge request or pull request in a UTC day, 1 to 1000. Pushes always run. Empty: the config file value."
          says={says("rerunLimitPerMR", "Re-run cap per MR/PR", capText(cfg.rerunLimitPerMR), () => set("rerunLimitPerMR", capValue(cfg.rerunLimitPerMR)))}
        >
          <Input
            type="number"
            aria-label="Re-run cap per MR/PR (per day)"
            min={1}
            max={1000}
            step={1}
            value={d.rerunLimitPerMR}
            disabled={busy}
            onChange={(e) => set("rerunLimitPerMR", e.target.value)}
          />
        </Setting>
        <Setting
          name="Re-run cap per repository"
          here={pinned("rerunLimitPerRepo")}
          help="The most re-runs across the whole repository in a UTC day, 1 to 1000. Empty: the config file value."
          says={says("rerunLimitPerRepo", "Re-run cap per repository", capText(cfg.rerunLimitPerRepo), () =>
            set("rerunLimitPerRepo", capValue(cfg.rerunLimitPerRepo)),
          )}
        >
          <Input
            type="number"
            aria-label="Re-run cap per repository (per day)"
            min={1}
            max={1000}
            step={1}
            value={d.rerunLimitPerRepo}
            disabled={busy}
            onChange={(e) => set("rerunLimitPerRepo", e.target.value)}
          />
        </Setting>
      </FoldCard>
      {/* Save sits in a bar that stays at the bottom of the window while the
          draft differs from what is saved. It covers the cards above; the
          comment footer and the model cards below save on their own. */}
      {(dirty || problem !== "") && (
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
    </>
  );
}

// ConfigBadge says custom for a value saved here and config file for one that
// follows the config file: the badge then says why the value is not this
// page's own.
function ConfigBadge({ here }: { here: boolean }) {
  return <SourceBadge source={here ? "here" : "config"} />;
}

// ConfigSays is the end of a saved value's help: what the config file gives,
// and the button that goes back to it.
function ConfigSays({ field, shown, disabled, onUse }: { field: string; shown: string; disabled: boolean; onUse: () => void }) {
  return (
    <>
      <span> The config file says {shown}.</span>{" "}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="h-7 px-2 text-xs"
        aria-label={`Use config file value for ${field}`}
        disabled={disabled}
        onClick={onUse}
      >
        Use config file value
      </Button>
    </>
  );
}

// Setting is one row of a card: its name with where its value comes from,
// its help, and its control on the right.
function Setting({ name, here, help, says, children }: { name: string; here: boolean; help: string; says: ReactNode; children: ReactNode }) {
  return (
    <div className={setRow}>
      <div>
        <div className={setName}>
          {name} <ConfigBadge here={here} />
        </div>
        <div className={setHelp}>
          {help}
          {says}
        </div>
      </div>
      <div className="grid gap-1.5">{children}</div>
    </div>
  );
}

// skillRow is a library skill in the global list; "skill" marks it.
const skillRow = "skill flex items-center gap-2 border-b px-4 py-2.5 text-sm";

// SkillPicker picks the global list among the library's skills, with the
// running total of their text against what a review takes.
function SkillPicker({
  library,
  missing,
  selected,
  disabled,
  onChange,
}: {
  library: LibrarySkill[];
  missing: string[];
  selected: string[];
  disabled: boolean;
  onChange: (names: string[]) => void;
}) {
  const total = library.filter((s) => selected.includes(s.name)).reduce((sum, s) => sum + s.size, 0);
  const over = total > skillBudget;
  return (
    <div role="group" aria-label="Global skills">
      {library.length === 0 && <div className={cn(cardText, "border-b")}>The library has no skills yet. Add some under Skills.</div>}
      {library.map((s) => (
        <div className={skillRow} key={s.name}>
          <Switch
            label={`Skill ${s.name}`}
            checked={selected.includes(s.name)}
            disabled={disabled}
            onChange={(on) => onChange(on ? [...selected, s.name] : selected.filter((n) => n !== s.name))}
          />
          <b className="min-w-0 grow font-semibold">{s.name}</b>
          <Badge variant="outline" className="text-muted-foreground font-normal">
            {bytesText(s.size)}
          </Badge>
        </div>
      ))}
      {missing.map((n) => (
        <div className={skillRow} key={`missing/${n}`}>
          <Switch
            label={`Skill ${n}`}
            checked={selected.includes(n)}
            disabled={disabled}
            onChange={(on) => onChange(on ? [...selected, n] : selected.filter((x) => x !== n))}
          />
          <b className="min-w-0 grow font-semibold">{n}</b>
          <span className="text-bad text-sm">not in the library</span>
        </div>
      ))}
      {missing.some((n) => selected.includes(n)) && (
        <div className={cardText}>
          {missing.filter((n) => selected.includes(n)).join(", ")} {missing.length === 1 ? "is" : "are"} no longer in the library.
          Saving removes {missing.length === 1 ? "it" : "them"} from the global skills.
        </div>
      )}
      {/* "problem" marks a total over the budget. */}
      <div className={cn("px-4 py-3 text-sm", over ? "problem text-bad" : "text-muted-foreground")}>
        Total {bytesText(total)} of {bytesText(skillBudget)}
      </div>
      {over && <div className="text-bad px-4 pb-3 text-sm">A review takes at most that much library skill text; the save will be refused.</div>}
      {selected.length === 0 && (
        <div className={cardText}>With no global skills, a repository that doesn&apos;t choose its own gets no skills and is not reviewed.</div>
      )}
    </div>
  );
}

// --- the models ---

const modelsKey = ["admin-models"];
const chainKey = ["admin-chain"];
const scanKey = ["admin-security-chain"];

const repositoriesText = (n: number) => `${n} ${n === 1 ? "repository" : "repositories"}`;

// Models is the list reviews can run on: the default, the global chain, and
// the form to add an entry. Keys are write-only: they are sent when typed
// and never shown.
function Models({ v }: { v: ModelsAdminView }) {
  const client = useQueryClient();
  const [adding, setAdding] = useState(false);
  return (
    <>
      <FoldCard
        label="Model list"
        title="Model list"
        actions={
          !adding && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={(e) => {
                // The form opens inside the card: a folded card opens first.
                openFoldOf(e.currentTarget);
                setAdding(true);
              }}
            >
              Add model
            </Button>
          )
        }
      >
        <MarkBanner entries={v.models} />
        <div className={cardText}>
          Review models below apply to every repository, unless its team or the repository has its own. Teams can use only
          the models where <b className="font-semibold">Teams may use it</b> is on.
        </div>
        {!v.canSetDefault && (
          <div className={cardText}>
            The config file has an llm: block, which is the default; change it there. The models below can still be added,
            changed and removed.
          </div>
        )}
        {v.models.length === 0 && <div className={cardText}>No models yet. Add one with Add model; the first is the default.</div>}
        {v.models.map((m) => (
          <ModelRow key={m.id} m={m} canSetDefault={v.canSetDefault} following={v.followingDefault} windowOff={v.windowOff} compactionOff={v.compactionOff} />
        ))}
        {adding && (
          <AddModelForm<ModelAdminView>
            path="/api/admin/models"
            testPath={paths.apiModelsTest}
            teamsMayUse
            windowOff={v.windowOff}
            compactionOff={v.compactionOff}
            onCancel={() => setAdding(false)}
            onAdded={() => {
              // The first entry is the default: the list says which.
              client.invalidateQueries({ queryKey: modelsKey });
              client.invalidateQueries({ queryKey: chainKey });
              client.invalidateQueries({ queryKey: ["repo-reviewers"] });
              client.invalidateQueries({ queryKey: ["repo"] });
            }}
          />
        )}
      </FoldCard>
      <GlobalChain />
    </>
  );
}

// tokensText is a model's tokens this month, against its limit when it has one.
const fmt = (n: number) => n.toLocaleString("en-US");
const tokensText = (used: number, limit: number | null) => `${fmt(used)}${limit === null ? "" : ` of ${fmt(limit)}`} tokens this month`;

function ModelRow({
  m,
  canSetDefault,
  following,
  windowOff,
  compactionOff,
}: {
  m: ModelAdminView;
  canSetDefault: boolean;
  following: number;
  windowOff: string;
  compactionOff: string;
}) {
  const client = useQueryClient();
  const write = useWrite();
  // A row shows its name, model and tokens; the rest opens on a click.
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState(false);
  // A change of the list moves what the chains and repository pages show.
  const changed = () => {
    client.invalidateQueries({ queryKey: modelsKey });
    client.invalidateQueries({ queryKey: chainKey });
    client.invalidateQueries({ queryKey: ["repo-reviewers"] });
    client.invalidateQueries({ queryKey: ["repo"] });
    client.invalidateQueries({ queryKey: ["repo-chain"] });
  };
  // A limit moves the bars here, the chains' tags and the team pages.
  const limitsChanged = () => {
    changed();
    client.invalidateQueries({ queryKey: ["team-chain"] });
    client.invalidateQueries({ queryKey: ["team-limits"] });
  };
  const makeDefault = useMutation({
    mutationFn: () => write<ModelsAdminView>("POST", `/api/admin/models/${encodeURIComponent(m.id)}/default`, {}),
    onSuccess: (list) => {
      client.setQueryData(modelsKey, list);
      client.invalidateQueries({ queryKey: chainKey });
      client.invalidateQueries({ queryKey: ["repo-reviewers"] });
      client.invalidateQueries({ queryKey: ["repo"] });
    },
  });
  const remove = useMutation({
    mutationFn: () => write<void>("DELETE", `/api/admin/models/${encodeURIComponent(m.id)}`),
    onSuccess: changed,
  });
  // The PUT needs the base URL: it is sent as it is.
  const forTeams = useMutation({
    mutationFn: (on: boolean) => write<ModelAdminView>("PUT", `/api/admin/models/${encodeURIComponent(m.id)}`, { baseURL: m.baseURL, teamsMayUse: on }),
    onSuccess: changed,
  });
  const clear = useMutation({
    mutationFn: () => write<void>("DELETE", paths.apiAdminModelMark(m.id)),
    onSuccess: changed,
  });
  const fromConfig = m.source === "config";
  const busy = makeDefault.isPending || remove.isPending || forTeams.isPending;
  const confirmRemove = () => {
    const chains = m.usedIn.length > 0 ? ` Reviews will skip it in: ${m.usedIn.join(", ")}.` : "";
    if (window.confirm(`Remove ${m.name}? Its key is deleted.${chains}`)) remove.mutate();
  };
  return (
    <div className="border-t" role="group" aria-label={m.name}>
      {/* "fold" draws the arrow, as on a card's title. */}
      <button type="button" className="fold items-center text-sm font-normal" aria-expanded={open} data-fold="" onClick={() => setOpen(!open)}>
        <b className="font-semibold">{m.name}</b>
        {m.default && <Badge variant="run">default</Badge>}
        {fromConfig && <SourceBadge source="config" />}
        {m.mark?.live && <Badge variant="warn">marked</Badge>}
        <span className="text-muted-foreground min-w-0 grow truncate font-mono text-xs">
          {m.provider} / {m.model}
        </span>
        {windowText(m.contextWindow, m.maxOutput) !== "" && (
          <span className="text-muted-foreground text-xs whitespace-nowrap" title="Context window / Max output">
            {windowText(m.contextWindow, m.maxOutput)}
          </span>
        )}
        <span className="text-muted-foreground text-xs whitespace-nowrap">{tokensText(m.used, m.limit)}</span>
      </button>
      <div className="grid justify-items-stretch gap-3 pr-4 pb-4 pl-9" hidden={!open}>
        {m.baseURL && <div className={hint}>Base URL {m.baseURL}</div>}
        <div className={hint}>{keyLine(m)}</div>
        {m.default && following > 0 && (
          <div className={hint}>
            {repositoriesText(following)} name no model and follow it.
          </div>
        )}
        <QuotaLine ariaLabel={`Tokens of ${m.name} this month`} use={{ used: m.used, limit: m.limit }} />
        <LimitField
          key={String(m.limit)}
          label={`Model limit of ${m.name}`}
          saveLabel={`Save the model limit of ${m.name}`}
          hint="Tokens per calendar month (UTC): input, cache read, cache write, output and reasoning. On every instance and repository. Empty: no limit."
          limit={m.limit}
          path={paths.apiAdminModelLimit(m.id)}
          onSaved={limitsChanged}
        />
        <ModelTeamLimits m={m} onChanged={limitsChanged} />
        {m.mark?.live && (
          <div className="flex items-center gap-3">
            <span className="text-warn min-w-0 grow text-sm">Marked: {markText(m.mark)}</span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              aria-label={`Clear mark of ${m.name}`}
              disabled={clear.isPending}
              onClick={() => clear.mutate()}
            >
              Clear mark
            </Button>
          </div>
        )}
        {!fromConfig && (
          <Label className="font-normal">
            <Switch label={`Teams may use ${m.name}`} checked={m.teamsMayUse} disabled={busy} onChange={(on) => forTeams.mutate(on)} />
            <span>Teams may use it</span>
          </Label>
        )}
        {/* Test comes first, and is there for the config file's entries too. */}
        {!editing && (
          <div className="flex flex-wrap gap-2">
            <ModelTestButton path={paths.apiModelTest(m.id)} label={`Test ${m.name}`} />
            {!fromConfig && (
              <Button type="button" variant="outline" size="sm" aria-label={`Edit ${m.name}`} disabled={busy} onClick={() => setEditing(true)}>
                Edit
              </Button>
            )}
            {!fromConfig && canSetDefault && !m.default && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-label={`Set ${m.name} as default`}
                disabled={busy}
                onClick={() => {
                  const moved =
                    following === 0
                      ? "No repository follows the default today."
                      : `The ${repositoriesText(following)} that name no model will review with it from now on.`;
                  if (window.confirm(`Make ${m.name} the default model? ${moved}`)) makeDefault.mutate();
                }}
              >
                Set as default
              </Button>
            )}
            {!fromConfig && !m.default && (
              <Button type="button" variant="destructive-outline" size="sm" aria-label={`Remove ${m.name}`} disabled={busy} onClick={confirmRemove}>
                Remove
              </Button>
            )}
          </div>
        )}
        {!fromConfig && m.default && !editing && <div className={hint}>Make another model the default to remove this one.</div>}
        {editing && (
          <EditModelForm
            m={m}
            path={`/api/admin/models/${encodeURIComponent(m.id)}`}
            testPath={paths.apiModelsTest}
            windowOff={windowOff}
            compactionOff={compactionOff}
            onDone={() => setEditing(false)}
            onSaved={changed}
          />
        )}
        {makeDefault.isError && <ErrorBox error={makeDefault.error} />}
        {remove.isError && <ErrorBox error={remove.error} />}
        {forTeams.isError && <ErrorBox error={forTeams.error} />}
        {clear.isError && <ErrorBox error={clear.error} />}
      </div>
    </div>
  );
}

const addLimitProblem = `Pick a team and type its limit: a whole number from 1 to ${quotaMax}.`;

// ModelTeamLimits is each team's limit on a global entry, folded until opened:
// the limit and that team's tokens on the entry this month, changed or
// removed in place, and a form to add one for a team with none.
function ModelTeamLimits({ m, onChanged }: { m: ModelAdminView; onChanged: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="grid justify-items-start gap-3">
      <Button type="button" variant="outline" size="sm" aria-expanded={open} onClick={() => setOpen(!open)}>
        Team limits ({m.teamLimits.length})
      </Button>
      {open && (
        <div className="grid w-full gap-3" role="group" aria-label={`Team limits on ${m.name}`}>
          {m.teamLimits.length === 0 && <div className={hint}>No team has a limit on it.</div>}
          {m.teamLimits.map((t) => (
            <TeamLimitRow key={t.teamId} m={m} t={t} onChanged={onChanged} />
          ))}
          <AddTeamLimit m={m} onAdded={onChanged} />
        </div>
      )}
    </div>
  );
}

function TeamLimitRow({ m, t, onChanged }: { m: ModelAdminView; t: TeamLimitView; onChanged: () => void }) {
  const write = useWrite();
  const remove = useMutation({
    mutationFn: () => write<void>("DELETE", paths.apiAdminModelTeamLimit(m.id, t.teamId)),
    onSuccess: () => onChanged(),
  });
  return (
    <div className="grid gap-2 rounded-md border p-3" role="group" aria-label={`Team ${t.team}`}>
      <div className="flex items-center gap-3">
        <b className="min-w-0 grow text-sm font-semibold">{t.team}</b>
        <Button
          type="button"
          variant="outline"
          size="sm"
          aria-label={`Remove the limit of ${t.team} on ${m.name}`}
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Remove
        </Button>
      </div>
      <QuotaLine ariaLabel={`Tokens of ${t.team} on ${m.name} this month`} use={{ used: t.used, limit: t.limit }} />
      <LimitField
        key={t.limit}
        label={`Limit of ${t.team} on ${m.name}`}
        saveLabel={`Save the limit of ${t.team} on ${m.name}`}
        hint="Empty: no limit for this team."
        limit={t.limit}
        path={paths.apiAdminModelTeamLimit(m.id, t.teamId)}
        onSaved={onChanged}
      />
      {remove.isError && <ErrorBox error={remove.error} />}
    </div>
  );
}

// AddTeamLimit gives a team with no limit on the entry one. The teams are
// read when the list is opened.
function AddTeamLimit({ m, onAdded }: { m: ModelAdminView; onAdded: () => void }) {
  const write = useWrite();
  const teams = useQuery({ queryKey: ["teams"], queryFn: () => api.get<TeamView[]>("/api/teams") });
  const [team, setTeam] = useState("");
  const [text, setText] = useState("");
  const [problem, setProblem] = useState("");
  const add = useMutation({
    mutationFn: ({ id, n }: { id: number; n: number }) => write<void>("PUT", paths.apiAdminModelTeamLimit(m.id, id), { monthlyTokens: n }),
    onSuccess: () => {
      setTeam("");
      setText("");
      onAdded();
    },
  });
  if (teams.isPending) return <Loading />;
  if (teams.isError) return <ErrorBox error={teams.error} />;
  const limited = new Set(m.teamLimits.map((t) => t.teamId));
  const free = teams.data.filter((t) => !limited.has(t.id));
  if (free.length === 0) {
    return <div className={hint}>{teams.data.length === 0 ? "No team yet." : "Every team has a limit on it."}</div>;
  }
  const submit = () => {
    const n = parseQuota(text);
    if (team === "" || n === null || n === undefined) {
      setProblem(addLimitProblem);
      return;
    }
    setProblem("");
    add.mutate({ id: Number(team), n });
  };
  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <NativeSelect className="w-48" aria-label={`Team to limit on ${m.name}`} value={team} onChange={(e) => setTeam(e.target.value)}>
          <option value="">Pick a team</option>
          {free.map((t) => (
            <option key={t.id} value={String(t.id)}>
              {t.name}
            </option>
          ))}
        </NativeSelect>
        <Input
          className="w-48"
          type="text"
          inputMode="numeric"
          aria-label={`New team limit on ${m.name}`}
          placeholder="tokens per month"
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
        <Button type="button" variant="outline" size="sm" aria-label={`Add a team limit on ${m.name}`} disabled={add.isPending} onClick={submit}>
          Add
        </Button>
      </div>
      {problem && <div className="text-bad text-sm">{problem}</div>}
      {add.isError && <ErrorBox error={add.error} />}
    </div>
  );
}

// GlobalChain is the global Review models: the models reviews use when
// neither a repository nor its owner team has its own. The config file's
// models come first, then the dashboard's in the order the admin puts them.
// Position 1 is the default. It has no Clear: no level is above it, and no
// models would stop every review.
function GlobalChain() {
  const client = useQueryClient();
  const write = useWrite();
  const chain = useQuery({ queryKey: chainKey, queryFn: () => api.get<ChainView>("/api/admin/chain") });
  const [note, setNote] = useState("");
  const changed = () => {
    client.invalidateQueries({ queryKey: modelsKey });
    client.invalidateQueries({ queryKey: ["repo"] });
    client.invalidateQueries({ queryKey: ["repo-chain"] });
    client.invalidateQueries({ queryKey: ["security-chain"] });
    client.invalidateQueries({ queryKey: ["team-security-chain"] });
    client.invalidateQueries({ queryKey: ["admin-security-chain"] });
  };
  const save = useMutation({
    mutationFn: (entries: ChainRef[]) => write<ChainView>("PUT", "/api/admin/chain", { entries }),
    onMutate: () => setNote(""),
    onSuccess: (next) => {
      client.setQueryData(chainKey, next);
      changed();
      setNote("Saved.");
    },
  });
  const clear = useMutation({
    mutationFn: (e: ChainEntryView) => write<void>("DELETE", paths.apiAdminModelMark(e.id)),
    onSuccess: () => {
      client.invalidateQueries({ queryKey: chainKey });
      client.invalidateQueries({ queryKey: ["repo-reviewers"] });
      changed();
    },
  });
  return (
    <FoldCard label="Review models" title="Review models">
      <div className={cardText}>
        {modelHelp} The first one is the default.
      </div>
      {chain.isPending && <Loading />}
      {chain.isError && <ErrorBox error={chain.error} />}
      {chain.isSuccess && (
        <ChainEditor
          // A new answer from the server starts the editor again from it.
          key={JSON.stringify(chain.data)}
          label="Review models"
          value={chain.data}
          choices={chain.data.choices}
          readOnly={chain.data.readOnly}
          allowEmpty
          busy={save.isPending}
          note={note}
          onSave={(entries) => save.mutate(entries)}
          onClear={(e) => clear.mutate(e)}
        />
      )}
      {save.isError && <ErrorBox error={save.error} />}
      {clear.isError && <ErrorBox error={clear.error} />}
    </FoldCard>
  );
}
