// The form that adds or changes a source of the knowledge base, an MCP server.
// The header value is write-only: it is sent when typed, lives in this form and
// nowhere else, and is never shown. Every text the server sends is shown as
// text only.
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { useId, useState, type FormEvent } from "react";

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
import { ErrorBox, Loading, SearchField, noFill, secretFill } from "./ui";

const newURLText = "Type the header value again to use a new URL.";
const brokenText = "Type the header value again.";
const teamsWarning =
  "Every team you pick can read every doc this source's account can read. Use one source per team to keep teams apart.";

const patternHelp =
  "One pattern per line. In a pattern, {name} takes one part of the path, * skips one, and ** at the end skips the rest.";
const inputHelp = "The text of an input is {url} (the whole link), {name} (a part of the pattern), or a fixed value.";

// hint is the look of a line of help.
const hint = "text-muted-foreground text-sm";
const field = "grid grid-cols-1 gap-2";
const tick = "accent-primary size-4 shrink-0";

// Pick is what the form holds of one tool: patterns is the text box.
type Pick = { on: boolean; patterns: string; inputs: Record<string, string>; checked: boolean };

const noPick: Pick = { on: false, patterns: "", inputs: {}, checked: false };

// textOf is the typed text of an input. The names come from a server, so
// "constructor" must not find what every object has.
const textOf = (inputs: Record<string, string>, name: string) => (Object.hasOwn(inputs, name) ? inputs[name] : "");

// Row is one tool in the list: of the server after a Connect, before it of the
// saved source. gone is a tool that the server no longer has.
type Row = { key: string; name: string; description: string; tool?: KnowledgeConnectToolView; gone: boolean };

function toolRows(source: KnowledgeSourceView | undefined, server: KnowledgeConnectView | null, picks: Map<string, Pick>): Row[] {
  const saved = source?.tools ?? [];
  if (server === null) return saved.map((t) => ({ key: t.name, name: t.name, description: t.description, gone: false }));
  const listed = new Set(server.tools.map((t) => t.name));
  const gone = [...picks.keys()].filter((name) => !listed.has(name));
  return [
    // First, so they are seen: the server refuses a save with one of them.
    ...gone.map((name) => ({
      key: `gone ${name}`,
      name,
      description: saved.find((t) => t.name === name)?.description ?? "",
      gone: true,
    })),
    // 2 tools can have the same shown name, so the place is part of the key.
    ...server.tools.map((t, i) => ({ key: `${i} ${t.name}`, name: t.name, description: t.description, tool: t, gone: false })),
  ];
}

// toolInputs are the ticked tools as they are sent. The saved ones come first
// and in their order: with nothing else changed, a Save then needs no server.
function toolInputs(source: KnowledgeSourceView | undefined, server: KnowledgeConnectView | null, picks: Map<string, Pick>): KnowledgeToolInput[] {
  const names = new Set([...(source?.tools.map((t) => t.name) ?? []), ...(server?.tools.map((t) => t.name) ?? []), ...picks.keys()]);
  return [...names].flatMap((name) => {
    const pick = picks.get(name);
    if (!pick?.on) return [];
    const tool = server?.tools.find((t) => t.name === name);
    // An input that the server no longer has is not on the page, so it can't be
    // emptied there: it is left out.
    const inputs = Object.entries(pick.inputs).filter(([input, text]) => text !== "" && (!tool || tool.inputs.some((i) => i.name === input)));
    const patterns = pick.patterns.split("\n").map((p) => p.trim()).filter((p) => p !== "");
    return [{ name, patterns, inputs: Object.fromEntries(inputs), checked: pick.checked }];
  });
}

// KnowledgeForm adds a source to a scope, or changes source. onClose is called
// after a Save and on Cancel.
export function KnowledgeForm({
  scope,
  source,
  onClose,
}: {
  scope: KnowledgeScope;
  source?: KnowledgeSourceView;
  onClose: () => void;
}) {
  const id = useId();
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
        (source?.tools ?? []).map((t) => [t.name, { on: true, patterns: t.patterns.join("\n"), inputs: t.inputs, checked: t.checked }]),
      ),
  );
  const [server, setServer] = useState<KnowledgeConnectView | null>(null);
  const [filter, setFilter] = useState("");
  // Which buttons were pressed while the value had to be typed again.
  const [refused, setRefused] = useState({ connect: false, save: false });
  const busy = useIsMutating({ mutationKey: askKey }) > 0;

  // The stored value goes only to the stored URL. The server compares the
  // trimmed text, and has the last word.
  const needsValue = source !== undefined && url.trim() !== source.url && value === "";

  const connectBody = (): KnowledgeConnectInput => ({
    ...(source ? { id: source.id } : {}),
    url: url.trim(),
    headerName: headerName.trim(),
    headerValue: value,
  });
  const sourceBody = (): KnowledgeSourceInput => ({
    ...connectBody(),
    name: name.trim(),
    description: description.trim(),
    tools: toolInputs(source, server, picks),
    teams: scope === "global" ? teams : [],
  });

  const connect = useMutation({
    mutationKey: askKey,
    mutationFn: (body: KnowledgeConnectInput) => write<KnowledgeConnectView>("POST", paths.apiKnowledgeConnect(scope), body),
    // The closure holds the header value: drop it with the form.
    gcTime: 0,
    onSuccess: setServer,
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
      onClose();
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

  const rows = toolRows(source, server, picks);
  const wanted = filter.trim().toLowerCase();
  const shown = rows.filter((r) => `${r.name}\n${r.description}`.toLowerCase().includes(wanted));
  // A new source shows the rest once its server has answered.
  const open = source !== undefined || server !== null;
  const title = source ? `Edit ${source.name}` : scope === "global" ? "Add source" : "Add team source";

  return (
    <form className="bg-card grid grid-cols-1 gap-4 rounded-lg border p-4 text-sm wrap-anywhere" aria-label={title} onSubmit={submit}>
      <h3 className="m-0 text-sm font-semibold">{title}</h3>
      <div className={field}>
        <Label htmlFor={`${id}-name`}>Name</Label>
        <Input id={`${id}-name`} type="text" {...noFill} maxLength={100} value={name} onChange={(e) => setName(e.target.value)} required />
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
      {connect.isError && <ErrorBox error={connect.error} />}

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

      {open && (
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
            {!server && <div className={hint}>Connect to see every tool and input of the server.</div>}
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
            {rows.length === 0 && <div className={hint}>{server ? "The server has no tools." : "No tool is offered."}</div>}
            {rows.length > 0 && shown.length === 0 && <div className={hint}>No tool matches.</div>}
            {shown.map((row) => (
              <ToolRow
                key={row.key}
                row={row}
                pick={picks.get(row.name) ?? noPick}
                // The tick stays for a tool that was saved with it, also
                // before a Connect.
                asksTick={row.tool ? !row.tool.readOnly : (source?.tools.some((t) => t.name === row.name && t.checked) ?? false)}
                onChange={(change) => patch(row.name, change)}
              />
            ))}
          </div>
          {scope === "global" && <TeamPicker selected={teams} onChange={setTeams} />}
          <KnowledgeTest path={paths.apiKnowledgeTest(scope)} body={() => (needsValue ? newURLText : sourceBody())} />
        </>
      )}

      {refused.save && needsValue && <ErrorBox error={new ApiError(0, newURLText)} />}
      {save.isError && <ErrorBox error={save.error} />}
      <div className="flex flex-wrap justify-end gap-2">
        <Button type="button" variant="outline" size="sm" disabled={save.isPending} onClick={onClose}>
          Cancel
        </Button>
        {open && (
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
  asksTick,
  onChange,
}: {
  row: Row;
  pick: Pick;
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
              <input type="checkbox" className={tick} checked={pick.checked} onChange={(e) => onChange({ checked: e.target.checked })} />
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
