// The form that adds or changes a source of the knowledge base, an MCP server.
// The header value is write-only: it is sent when typed, lives in this form and
// nowhere else, and is never shown. Every text the server sends is shown as
// text only.
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { useId, useRef, useState, type FormEvent } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";

import {
  ApiError,
  api,
  paths,
  type KnowledgeConnectInput,
  type KnowledgeConnectToolView,
  type KnowledgeConnectView,
  type KnowledgeScope,
  type KnowledgeSourceInput,
  type KnowledgeSourceView,
  type KnowledgeToolInput,
  type TeamView,
} from "./api";
import { askKey, KnowledgeTest } from "./KnowledgeTest";
import { useWrite } from "./layout/write";
import { ErrorBox, Loading, SearchField, focusLost, noFill, secretFill } from "./ui";

const newURLText = "Type the header value again to use a new URL.";
const brokenText = "Type the header value again.";
const teamsWarning =
  "Every team you pick can read every doc this source's account can read. Use one source per team to keep teams apart.";

const patternHelp =
  "One pattern per line. In a pattern, {name} takes one part of the path, * skips one, and ** at the end skips the rest.";
const inputHelp = "The text of an input is {url} (the whole link), {name} (a part of the pattern), or a fixed value.";
const movedText = "The address changed. Connect again to see the tools of this server.";

// hint is the look of a line of help.
const hint = "text-muted-foreground text-sm";
const field = "grid grid-cols-1 gap-2";
const tick = "accent-primary size-4 shrink-0";

// Pick is what the form holds of one tool: patterns is the text box, and
// tickedAt the addresses at which a person ticked that the tool only reads. A
// tick made for one server says nothing about another one. asked is whether
// the tool was ticked at all: its tick box then stays before a Connect.
type Pick = { on: boolean; patterns: string; inputs: Record<string, string>; tickedAt: string[]; asked: boolean };

const noPick: Pick = { on: false, patterns: "", inputs: {}, tickedAt: [], asked: false };

// textOf is the typed text of an input. The names come from a server, so
// "constructor" must not find what every object has.
const textOf = (inputs: Record<string, string>, name: string) => (Object.hasOwn(inputs, name) ? inputs[name] : "");

// Row is one tool in the list: of the server after a Connect, before it one
// that the form holds. gone is a tool that the server no longer has.
type Row = { key: string; name: string; description: string; tool?: KnowledgeConnectToolView; gone: boolean };

// toolRows has a row for every ticked tool, so a Save sends no tool that the
// page does not show, and for every tool that was saved when the form opened.
function toolRows(
  source: KnowledgeSourceView | undefined,
  saved: Set<string>,
  server: KnowledgeConnectView | null,
  picks: Map<string, Pick>,
): Row[] {
  const kept = [...picks].filter(([name, pick]) => pick.on || saved.has(name)).map(([name]) => name);
  const row = (key: string, name: string, gone: boolean): Row => ({
    key,
    name,
    description: source?.tools.find((t) => t.name === name)?.description ?? "",
    gone,
  });
  if (server === null) return kept.map((name) => row(name, name, false));
  const listed = new Set(server.tools.map((t) => t.name));
  return [
    // First, so they are seen: the server refuses a save with one of them.
    ...kept.filter((name) => !listed.has(name)).map((name) => row(`gone ${name}`, name, true)),
    // 2 tools can have the same shown name, so the place is part of the key.
    ...server.tools.map((t, i) => ({ key: `${i} ${t.name}`, name: t.name, description: t.description, tool: t, gone: false })),
  ];
}

// toolInputs are the ticked tools as they are sent to address. A Map keeps the
// order in which its keys came, so the saved tools come first and in their
// order: with nothing else changed, a Save then needs no server.
function toolInputs(server: KnowledgeConnectView | null, picks: Map<string, Pick>, address: string): KnowledgeToolInput[] {
  return [...picks].flatMap(([name, pick]) => {
    if (!pick.on) return [];
    const tool = server?.tools.find((t) => t.name === name);
    // An input that the server no longer has is not on the page, so it can't be
    // emptied there: it is left out.
    const inputs = Object.entries(pick.inputs).filter(([input, text]) => text !== "" && (!tool || tool.inputs.some((i) => i.name === input)));
    const patterns = pick.patterns.split("\n").map((p) => p.trim()).filter((p) => p !== "");
    return [{ name, patterns, inputs: Object.fromEntries(inputs), checked: pick.tickedAt.includes(address) }];
  });
}

// KnowledgeForm adds a source to a scope, or changes source. onClose is called
// after a Save and on Cancel; focus says whether the focus goes away with the
// form.
export function KnowledgeForm({
  scope,
  source,
  onClose,
}: {
  scope: KnowledgeScope;
  source?: KnowledgeSourceView;
  onClose: (focus: boolean) => void;
}) {
  const id = useId();
  const form = useRef<HTMLFormElement>(null);
  const close = () => onClose(focusLost(form.current));
  const write = useWrite();
  const client = useQueryClient();
  const [name, setName] = useState(source?.name ?? "");
  const [description, setDescription] = useState(source?.description ?? "");
  const [url, setURL] = useState(source?.url ?? "");
  const [headerName, setHeaderName] = useState(source?.headerName ?? "Authorization");
  const [value, setValue] = useState("");
  const [teams, setTeams] = useState<number[]>(() => source?.teams.map((t) => t.id) ?? []);
  const [picks, setPicks] = useState(
    () =>
      new Map<string, Pick>(
        (source?.tools ?? []).map((t) => [
          t.name,
          { on: true, patterns: t.patterns.join("\n"), inputs: t.inputs, tickedAt: source && t.checked ? [source.url] : [], asked: t.checked },
        ]),
      ),
  );
  const [saved] = useState(() => new Set(source?.tools.map((t) => t.name)));
  // The answer of the last Connect, with the address that was asked.
  const [answer, setAnswer] = useState<{ url: string; server: KnowledgeConnectView } | null>(null);
  // A new source shows the rest of the form from the first answer on, and it
  // stays, so nothing that was typed goes out of sight.
  const [opened, setOpened] = useState(source !== undefined);
  const [filter, setFilter] = useState("");
  // Which buttons were pressed while the value had to be typed again.
  const [refused, setRefused] = useState({ connect: false, save: false });
  const busy = useIsMutating({ mutationKey: askKey }) > 0;

  const address = url.trim();
  // An answer counts only while the field has the address that was asked.
  const server = answer?.url === address ? answer.server : null;
  const moved = answer !== null && server === null;

  // The stored value goes only to the stored URL. The server compares the
  // trimmed text, and has the last word.
  const needsValue = source !== undefined && address !== source.url && value === "";

  const connectBody = (): KnowledgeConnectInput => ({
    ...(source ? { id: source.id } : {}),
    url: address,
    headerName: headerName.trim(),
    headerValue: value,
  });
  const sourceBody = (): KnowledgeSourceInput => ({
    ...connectBody(),
    name: name.trim(),
    description: description.trim(),
    tools: toolInputs(server, picks, address),
    teams: scope === "global" ? teams : [],
  });

  const connect = useMutation({
    mutationKey: askKey,
    mutationFn: (body: KnowledgeConnectInput) => write<KnowledgeConnectView>("POST", paths.apiKnowledgeConnect(scope), body),
    // The closure holds the header value: drop it with the form.
    gcTime: 0,
    onSuccess: (server, body) => {
      setAnswer({ url: body.url, server });
      setOpened(true);
    },
    onError: () => setAnswer(null),
  });
  const save = useMutation({
    mutationKey: askKey,
    mutationFn: (body: KnowledgeSourceInput) =>
      source
        ? write<KnowledgeSourceView>("PUT", paths.apiKnowledgeSource(scope, source.id), body)
        : write<KnowledgeSourceView>("POST", paths.apiKnowledge(scope), body),
    gcTime: 0,
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["knowledge"] }),
        client.invalidateQueries({ queryKey: ["repo-knowledge"] }),
      ]);
      close();
    },
  });

  const runConnect = () => {
    setRefused((r) => ({ ...r, connect: needsValue }));
    if (needsValue) connect.reset();
    else connect.mutate(connectBody());
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setRefused((r) => ({ ...r, save: needsValue }));
    if (needsValue) save.reset();
    else save.mutate(sourceBody());
  };

  const patch = (tool: string, change: Partial<Pick>) =>
    setPicks((old) => new Map(old).set(tool, { ...(old.get(tool) ?? noPick), ...change }));

  const rows = toolRows(source, saved, server, picks);
  const wanted = filter.trim().toLowerCase();
  const shown = rows.filter((r) => `${r.name}\n${r.description}`.toLowerCase().includes(wanted));
  const title = source ? `Edit ${source.name}` : scope === "global" ? "Add source" : "Add team source";

  return (
    <form
      ref={form}
      className="bg-card grid grid-cols-1 gap-4 rounded-lg border p-4 text-sm wrap-anywhere"
      aria-label={title}
      onSubmit={submit}
    >
      <h3 className="m-0 text-sm font-semibold">{title}</h3>
      <div className={field}>
        <Label htmlFor={`${id}-name`}>Name</Label>
        <Input
          id={`${id}-name`}
          type="text"
          {...noFill}
          maxLength={100}
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
          autoFocus
        />
      </div>
      <div className={field}>
        <Label htmlFor={`${id}-url`}>MCP server URL</Label>
        <Input
          id={`${id}-url`}
          type="text"
          inputMode="url"
          {...noFill}
          spellCheck={false}
          placeholder="https://mcp.example.com/mcp"
          value={url}
          onChange={(e) => setURL(e.target.value)}
          required
        />
        <div className={hint}>HTTP only. A server that runs as a local process (npx) needs its own Deployment first.</div>
      </div>
      <div className={field}>
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-[12rem_minmax(0,1fr)]">
          <div className={field}>
            <Label htmlFor={`${id}-header`}>Header name</Label>
            <Input
              id={`${id}-header`}
              type="text"
              {...noFill}
              spellCheck={false}
              value={headerName}
              onChange={(e) => setHeaderName(e.target.value)}
            />
          </div>
          <div className={field}>
            <Label htmlFor={`${id}-value`}>Header value</Label>
            <Input
              id={`${id}-value`}
              type="password"
              {...secretFill}
              spellCheck={false}
              placeholder={source ? "Empty keeps the stored value" : "Bearer …"}
              value={value}
              onChange={(e) => setValue(e.target.value)}
            />
          </div>
        </div>
        {source?.headerBroken && value === "" && <div className="text-warn">{brokenText}</div>}
        <div className={hint}>Use a bot account that can read only the docs a review needs. Stored encrypted. Never shown again.</div>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button type="button" variant="outline" size="sm" disabled={busy} onClick={runConnect}>
          {connect.isPending && <LoaderCircle className="animate-spin" aria-hidden="true" />}
          {connect.isPending ? "Connecting…" : "Connect and list tools"}
        </Button>
        {connect.isPending && (
          <span className={hint} role="status">
            This can take up to 45 seconds.
          </span>
        )}
        {!connect.isPending && server && (
          <span className={hint} role="status">
            {server.tools.length} {server.tools.length === 1 ? "tool" : "tools"} · {server.tools.filter((t) => t.problem === "").length} can
            be offered
          </span>
        )}
      </div>
      {refused.connect && needsValue && <ErrorBox error={new ApiError(0, newURLText)} />}
      {/* An error is about the address that was asked. */}
      {connect.isError && connect.variables.url === address && <ErrorBox error={connect.error} />}

      {server && (
        <section className="bg-muted/40 grid grid-cols-1 gap-1 rounded-md border px-3 py-2" aria-label="About this server">
          <h4 className="m-0 text-sm font-semibold">About this server</h4>
          <div>
            <b className="font-semibold">{server.name}</b>
            {server.version !== "" && <span className="text-muted-foreground"> · version {server.version}</span>}
          </div>
          {server.description !== "" && <div className="whitespace-pre-wrap">{server.description}</div>}
          <div className="text-muted-foreground text-xs">The server wrote this text. The review model never sees it.</div>
        </section>
      )}

      {opened && (
        <>
          <div className={field}>
            <Label htmlFor={`${id}-description`}>Your description (shown to repositories)</Label>
            <Input
              id={`${id}-description`}
              type="text"
              {...noFill}
              maxLength={500}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </div>
          <div className={field}>
            <h4 className="m-0 text-sm font-semibold">Tools on this server</h4>
            <div className={hint}>
              Offer a tool by saying which links it reads and which input takes the link. Only read-only tools that read one item by
              its link can be offered.
            </div>
            {moved && <div className="text-warn">{movedText}</div>}
            {answer === null && <div className={hint}>Connect to see every tool and input of the server.</div>}
            {rows.length > 0 && (
              <div
                className="flex"
                onKeyDown={(e) => {
                  // Enter in the filter does not save the form.
                  if (e.key === "Enter") e.preventDefault();
                }}
              >
                <SearchField label="Filter tools" placeholder="Filter tools" value={filter} onChange={setFilter} />
              </div>
            )}
            {rows.length === 0 && !moved && <div className={hint}>{server ? "The server has no tools." : "No tool is offered."}</div>}
            {rows.length > 0 && shown.length === 0 && <div className={hint}>No tool matches.</div>}
            {shown.map((row) => (
              <ToolRow
                key={row.key}
                row={row}
                pick={picks.get(row.name) ?? noPick}
                address={address}
                // Before a Connect, the tick shows for a tool that was saved
                // with it or ticked since.
                asksTick={row.tool ? !row.tool.readOnly : (picks.get(row.name)?.asked ?? false)}
                onChange={(change) => patch(row.name, change)}
              />
            ))}
          </div>
          {scope === "global" && <TeamPicker selected={teams} onChange={setTeams} />}
          <KnowledgeTest path={paths.apiKnowledgeTest(scope)} body={() => (needsValue ? newURLText : sourceBody())} />
        </>
      )}

      {refused.save && needsValue && <ErrorBox error={new ApiError(0, newURLText)} />}
      {save.isError && save.variables.url === address && <ErrorBox error={save.error} />}
      <div className="flex flex-wrap justify-end gap-2">
        <Button type="button" variant="outline" size="sm" disabled={save.isPending} onClick={close}>
          Cancel
        </Button>
        {opened && (
          <Button type="submit" size="sm" disabled={busy}>
            Save
          </Button>
        )}
      </div>
    </form>
  );
}

// ToolRow is one tool: the tick that offers it, what the server says about it
// and, when ticked, which links it reads and what its inputs get.
function ToolRow({
  row,
  pick,
  address,
  asksTick,
  onChange,
}: {
  row: Row;
  pick: Pick;
  address: string;
  asksTick: boolean;
  onChange: (change: Partial<Pick>) => void;
}) {
  const id = useId();
  const { tool } = row;
  const problem = tool?.problem ?? "";
  const blocked = row.gone || problem !== "";
  // Before a Connect, the inputs are the ones that have a text.
  const inputs = tool?.inputs ?? Object.keys(pick.inputs).map((name) => ({ name, type: "", description: "", required: false }));
  const label = (i: { name: string; type: string; required: boolean }) => {
    const about = [i.type, i.required ? "required" : ""].filter((x) => x !== "").join(", ");
    return about === "" ? i.name : `${i.name} (${about})`;
  };
  return (
    <div className="grid grid-cols-1 gap-2 rounded-md border p-3" role="group" aria-label={row.name}>
      <div className="flex items-start gap-2">
        <input
          type="checkbox"
          className={`${tick} mt-0.5`}
          aria-label={`Offer ${row.name}`}
          checked={pick.on}
          // A tool that can't be offered can still be unticked.
          disabled={blocked && !pick.on}
          onChange={(e) => onChange({ on: e.target.checked })}
        />
        <div className="grid min-w-0 flex-1 grid-cols-1 gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <b className="min-w-0 font-mono text-xs font-semibold break-all">{row.name}</b>
            {tool?.readOnly && <Badge variant="ok">read-only</Badge>}
          </div>
          {row.description !== "" && <div className="text-muted-foreground text-xs">{row.description}</div>}
          {tool && !pick.on && inputs.length > 0 && (
            <div className="text-muted-foreground font-mono text-xs break-all">inputs: {inputs.map(label).join(", ")}</div>
          )}
          {problem !== "" && <div className="text-warn text-xs">Can't be offered: {problem}</div>}
          {row.gone && <div className="text-warn text-xs">The server no longer has this tool. Untick it to save.</div>}
        </div>
      </div>
      {pick.on && !blocked && (
        <div className="grid grid-cols-1 gap-3 sm:pl-6">
          <div className={field}>
            <Label htmlFor={`${id}-patterns`}>Reads links like</Label>
            <Textarea
              id={`${id}-patterns`}
              className="font-mono text-xs break-all"
              {...noFill}
              spellCheck={false}
              placeholder="https://docs.example.com/pages/{id}"
              value={pick.patterns}
              onChange={(e) => onChange({ patterns: e.target.value })}
            />
            <div className="text-muted-foreground text-xs">{patternHelp}</div>
          </div>
          {inputs.length > 0 && <div className="text-muted-foreground text-xs">{inputHelp}</div>}
          {inputs.map((input, i) => (
            <div className={field} key={input.name}>
              <Label htmlFor={`${id}-input-${i}`} className="leading-snug break-all">
                {label(input)}
              </Label>
              <Input
                id={`${id}-input-${i}`}
                type="text"
                {...noFill}
                spellCheck={false}
                value={textOf(pick.inputs, input.name)}
                onChange={(e) => onChange({ inputs: { ...pick.inputs, [input.name]: e.target.value } })}
              />
              {input.description !== "" && <div className="text-muted-foreground text-xs">{input.description}</div>}
            </div>
          ))}
          {asksTick && (
            <Label className="font-normal">
              <input
                type="checkbox"
                className={tick}
                checked={pick.tickedAt.includes(address)}
                onChange={(e) =>
                  onChange({
                    asked: true,
                    tickedAt: e.target.checked ? [...pick.tickedAt, address] : pick.tickedAt.filter((a) => a !== address),
                  })
                }
              />
              <span>I checked that this tool only reads</span>
            </Label>
          )}
        </div>
      )}
    </div>
  );
}

// TeamPicker picks the teams that a global source serves.
function TeamPicker({ selected, onChange }: { selected: number[]; onChange: (ids: number[]) => void }) {
  const teams = useQuery({ queryKey: ["teams"], queryFn: () => api.get<TeamView[]>("/api/teams") });
  return (
    <fieldset className="m-0 grid min-w-0 grid-cols-1 gap-2">
      <legend>Teams that may use it</legend>
      {teams.isPending && <Loading />}
      {teams.isError && <ErrorBox error={teams.error} />}
      {teams.data?.length === 0 && <div className={hint}>No team yet.</div>}
      <div className="flex flex-wrap gap-x-4 gap-y-2">
        {teams.data?.map((t) => (
          <Label key={t.id} className="min-w-0 leading-snug font-normal break-all">
            <input
              type="checkbox"
              className={tick}
              checked={selected.includes(t.id)}
              onChange={(e) => onChange(e.target.checked ? [...selected, t.id] : selected.filter((x) => x !== t.id))}
            />
            <span>{t.name}</span>
          </Label>
        ))}
      </div>
      <div className={hint}>None by default. Only these teams' repositories see this source.</div>
      <div className="text-warn">{teamsWarning}</div>
    </fieldset>
  );
}
