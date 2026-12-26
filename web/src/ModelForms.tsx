// The forms that add and change a model entry, for the admin's list of
// models and a team's own. Keys are write-only: a key is sent when typed,
// the input is emptied after, and no key is ever shown.
import { useMutation } from "@tanstack/react-query";
import { useRef, useState, type FormEvent } from "react";

import { cn } from "@/lib/utils";

import { Button } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect } from "@/components/ui/native-select";

import { ApiError, type SecretView } from "./api";
import { useWrite } from "./layout/write";
import { ModelTestButton } from "./ModelTest";
import { ErrorBox, Switch, count, noFill, secretFill, secretText } from "./ui";

// providers are the opencode provider IDs offered in the list. Any other
// ID can still be typed under "Other".
const providers: [string, string][] = [
  ["anthropic", "Anthropic (Claude)"],
  ["openai", "OpenAI"],
  ["google", "Google (Gemini)"],
  ["deepseek", "DeepSeek"],
  ["openrouter", "OpenRouter"],
  ["groq", "Groq"],
  ["mistral", "Mistral"],
  ["xai", "xAI (Grok)"],
];

const nameHelp = "Up to 64 letters, digits, spaces and . _ : / + -. After a backup model reviews a change, the comment names it.";
const baseURLHelp = "Empty uses the provider's own API. Set it for a proxy or an OpenAI-compatible server.";
const noKeyURLHelp = "Required for a model with no API key: the address of your OpenAI-compatible server.";
const noKeyURLText = "A model with no API key needs a base URL.";
const noKeyHelp = "For a model server of your own that takes no key. Reviews then send no key to it.";

const compactionHelp =
  "The model writes a summary and continues, instead of failing. Turn this on for a model with a small context window. If opencode does not know this model, also set Context window and Max output.";
const contextWindowHelp =
  "Leave empty for models opencode knows. Set them for a model id it does not know: the context window from the provider's page.";
const maxOutputHelp =
  "The most one reply may need, thinking included. 64,000 is enough for reviews and scans. A provider that counts it against a rate limit throttles a higher value.";

// parseTokens reads a token count typed in a field: commas, underscores and
// spaces are dropped. Empty is null (opencode's own value), digits only are
// the number, and anything else is undefined. The API answers for the range.
export function parseTokens(text: string): number | null | undefined {
  const t = text.replace(/[,_\s]/g, "");
  if (t === "") return null;
  return /^\d+$/.test(t) ? Number(t) : undefined;
}

// windowText is a model's context window and max output for a list, as
// "1M / 64k" with a missing one as "–". It is empty when both are null.
export function windowText(contextWindow: number | null, maxOutput: number | null): string {
  if (contextWindow === null && maxOutput === null) return "";
  return `${contextWindow === null ? "–" : count(contextWindow)} / ${maxOutput === null ? "–" : count(maxOutput)}`;
}

// readWindow parses the 2 fields. It gives the message to show when one is
// not a whole number.
function readWindow(
  contextWindow: string,
  maxOutput: string,
): { contextWindow: number | null; maxOutput: number | null } | string {
  const c = parseTokens(contextWindow);
  if (c === undefined) return "Context window is a whole number of tokens, or empty.";
  const o = parseTokens(maxOutput);
  if (o === undefined) return "Max output is a whole number of tokens, or empty.";
  return { contextWindow: c, maxOutput: o };
}

// WindowFields are the Context window and Max output inputs, with their help
// and, when Jobs do not get the values yet, the line that says why.
function WindowFields({
  id,
  contextWindow,
  maxOutput,
  onContextWindow,
  onMaxOutput,
  windowOff,
}: {
  id: string;
  contextWindow: string;
  maxOutput: string;
  onContextWindow: (v: string) => void;
  onMaxOutput: (v: string) => void;
  windowOff: string;
}) {
  return (
    <>
      <div className="grid gap-2">
        <Label htmlFor={`${id}-context-window`}>Context window</Label>
        <Input
          id={`${id}-context-window`}
          type="text"
          inputMode="numeric"
          {...noFill}
          spellCheck={false}
          placeholder="opencode's"
          value={contextWindow}
          onChange={(e) => onContextWindow(e.target.value)}
        />
        <div className={hint}>{contextWindowHelp}</div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor={`${id}-max-output`}>Max output</Label>
        <Input
          id={`${id}-max-output`}
          type="text"
          inputMode="numeric"
          {...noFill}
          spellCheck={false}
          placeholder="opencode's"
          value={maxOutput}
          onChange={(e) => onMaxOutput(e.target.value)}
        />
        <div className={hint}>{maxOutputHelp}</div>
      </div>
      {windowOff !== "" && (
        <div className={cn(hint, (contextWindow.trim() !== "" || maxOutput.trim() !== "") && "problem text-bad")}>{windowOff}</div>
      )}
    </>
  );
}

// hint is the look of the line of help under a field.
const hint = "text-muted-foreground text-sm";

// keyLine is the key state of an entry in a list: "No key" for one that
// needs none, else whether a key is set.
export function keyLine(m: { key: SecretView; noKey: boolean }): string {
  return m.noKey ? "No key" : `Key ${secretText(m.key)}`;
}

// NoKeyBox is the tick for a model that needs no API key. Ticked, the form
// hides the key and needs a base URL.
function NoKeyBox({ id, checked, onChange }: { id: string; checked: boolean; onChange: (on: boolean) => void }) {
  return (
    <div className="grid gap-2">
      <Label htmlFor={id} className="font-normal">
        <input
          id={id}
          type="checkbox"
          className="accent-primary size-4 shrink-0"
          checked={checked}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span>This model needs no API key</span>
      </Label>
      <div className={hint}>{noKeyHelp}</div>
    </div>
  );
}

// CompactionBox is the tick that lets a full context be summarized, with its
// help and, when Jobs do not compact yet, the line that says why.
function CompactionBox({ id, checked, onChange, off }: { id: string; checked: boolean; onChange: (on: boolean) => void; off: string }) {
  return (
    <div className="grid gap-2">
      <Label htmlFor={id} className="font-normal">
        <input
          id={id}
          type="checkbox"
          className="accent-primary size-4 shrink-0"
          checked={checked}
          onChange={(e) => onChange(e.target.checked)}
          aria-describedby={off === "" ? `${id}-help` : `${id}-help ${id}-off`}
        />
        <span>Compact when the context is full</span>
      </Label>
      <div id={`${id}-help`} className={hint}>
        {compactionHelp}
      </div>
      {off !== "" && (
        <div id={`${id}-off`} className={cn(hint, checked && "problem text-bad")}>
          {off}
        </div>
      )}
    </div>
  );
}

// sameBaseURL says whether 2 base URLs are the same, as the server compares
// them: trimmed, and with one trailing "/" dropped.
export function sameBaseURL(a: string, b: string): boolean {
  const norm = (u: string) => u.trim().replace(/\/$/, "");
  return norm(a) === norm(b);
}

// AddModelForm adds an entry with a POST to path: its name, provider, model,
// base URL, context window, max output, compaction tick and key, and with
// teamsMayUse, the admins' switch that lets team chains use it. onAdded gets
// the new entry's name. With onCancel, the form sits inside the caller's
// Models card, opened by its Add model button, with a Cancel beside Add
// model; without, it is a card of its own. Test sends the provider, model,
// base URL and key typed to testPath, and adds nothing. Ticked as needing no
// API key, the form has no key field, needs a base URL, and sends noKey in
// place of the key.
export function AddModelForm<T extends { name: string }>({
  path,
  testPath,
  teamsMayUse,
  windowOff,
  compactionOff,
  onAdded,
  onCancel,
}: {
  path: string;
  testPath: string;
  teamsMayUse?: boolean;
  windowOff: string;
  compactionOff: string;
  onAdded: (added: T) => void;
  onCancel?: () => void;
}) {
  const inCard = onCancel !== undefined;
  const write = useWrite();
  const [name, setName] = useState("");
  const [choice, setChoice] = useState("");
  const [otherID, setOtherID] = useState("");
  const [model, setModel] = useState("");
  const [baseURL, setBaseURL] = useState("");
  const [contextWindow, setContextWindow] = useState("");
  const [maxOutput, setMaxOutput] = useState("");
  const [compaction, setCompaction] = useState(false);
  const [refusal, setRefusal] = useState("");
  const [key, setKey] = useState("");
  const [noKey, setNoKey] = useState(false);
  const [forTeams, setForTeams] = useState(false);
  const [note, setNote] = useState("");
  // testRound starts the Test button again (no text, no result, no key held)
  // when a value Test sends changes, and after an add: a result was for the
  // old values.
  const [testRound, setTestRound] = useState(0);
  const retest = () => setTestRound((n) => n + 1);
  const add = useMutation({
    mutationFn: (body: Record<string, string | boolean | number | null>) => write<T>("POST", path, body),
    // The closure holds the key: drop it with the input, not after 5 minutes.
    gcTime: 0,
    onMutate: () => setNote(""),
    onSuccess: (added) => {
      setName("");
      setChoice("");
      setOtherID("");
      setModel("");
      setBaseURL("");
      setContextWindow("");
      setMaxOutput("");
      setCompaction(false);
      setKey("");
      setNoKey(false);
      retest();
      setForTeams(false);
      setNote(`Added ${added.name}.`);
      onAdded(added);
      // Let go of the finished add too: its variables hold the key.
      add.reset();
    },
  });
  // testBody is what Test sends: a new entry needs its key, or a base URL
  // when it needs no key.
  const testBody = () => {
    if (noKey && baseURL.trim() === "") return noKeyURLText;
    if (!noKey && key === "") return "Type the API key to test.";
    return {
      provider: (choice === "other" ? otherID : choice).trim(),
      model: model.trim(),
      baseURL: baseURL.trim(),
      ...(noKey ? { noKey: true } : { apiKey: key }),
    };
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const w = readWindow(contextWindow, maxOutput);
    setRefusal(typeof w === "string" ? w : "");
    if (typeof w === "string") return;
    if (noKey && baseURL.trim() === "") {
      setRefusal(noKeyURLText);
      return;
    }
    add.mutate({
      name: name.trim(),
      provider: (choice === "other" ? otherID : choice).trim(),
      model: model.trim(),
      baseURL: baseURL.trim(),
      // An empty field is not sent: the model keeps opencode's value.
      ...(w.contextWindow !== null ? { contextWindow: w.contextWindow } : {}),
      ...(w.maxOutput !== null ? { maxOutput: w.maxOutput } : {}),
      ...(compaction ? { compaction: true } : {}),
      ...(noKey ? { noKey: true } : { apiKey: key }),
      ...(teamsMayUse ? { teamsMayUse: forTeams } : {}),
    });
  };
  const body = (
    <div className="grid gap-4 p-4">
      <div className="grid gap-2">
        <Label htmlFor="llm-name">Name</Label>
        <Input
          id="llm-name"
          type="text"
          {...noFill}
          spellCheck={false}
          maxLength={64}
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
        />
        <div className={hint}>{nameHelp}</div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="llm-provider">Provider</Label>
        <NativeSelect
          id="llm-provider"
          value={choice}
          onChange={(e) => {
            setChoice(e.target.value);
            retest();
          }}
          required
        >
          <option value="" disabled>
            Choose a provider
          </option>
          {providers.map(([id, label]) => (
            <option key={id} value={id}>
              {label}
            </option>
          ))}
          <option value="other">Other (type its ID)</option>
        </NativeSelect>
      </div>
      {choice === "other" && (
        <div className="grid gap-2">
          <Label htmlFor="llm-provider-id">Provider ID</Label>
          <Input
            id="llm-provider-id"
            type="text"
            {...noFill}
            spellCheck={false}
            value={otherID}
            onChange={(e) => {
              setOtherID(e.target.value);
              retest();
            }}
            required
          />
          <div className={hint}>The provider's ID in opencode. With a Base URL, it is any OpenAI-compatible server.</div>
        </div>
      )}
      <div className="grid gap-2">
        <Label htmlFor="llm-model">Model</Label>
        <Input
          id="llm-model"
          type="text"
          {...noFill}
          spellCheck={false}
          value={model}
          onChange={(e) => {
            setModel(e.target.value);
            retest();
          }}
          required
        />
        <div className={hint}>The model's ID as the provider names it.</div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="llm-base-url">Base URL</Label>
        <Input
          id="llm-base-url"
          type="text"
          {...noFill}
          spellCheck={false}
          placeholder={noKey ? "" : "the provider's own"}
          value={baseURL}
          onChange={(e) => {
            setBaseURL(e.target.value);
            retest();
          }}
          required={noKey}
        />
        <div className={hint}>{noKey ? noKeyURLHelp : baseURLHelp}</div>
      </div>
      <WindowFields
        id="llm"
        contextWindow={contextWindow}
        maxOutput={maxOutput}
        onContextWindow={setContextWindow}
        onMaxOutput={setMaxOutput}
        windowOff={windowOff}
      />
      <CompactionBox id="llm-compaction" checked={compaction} onChange={setCompaction} off={compactionOff} />
      <NoKeyBox
        id="llm-no-key"
        checked={noKey}
        onChange={(on) => {
          setNoKey(on);
          // A typed key is not kept while the box is ticked.
          if (on) setKey("");
          retest();
        }}
      />
      {!noKey && (
        <div className="grid gap-2">
          <Label htmlFor="llm-api-key">API key</Label>
          <Input
            id="llm-api-key"
            type="password"
            {...secretFill}
            spellCheck={false}
            value={key}
            onChange={(e) => {
              setKey(e.target.value);
              retest();
            }}
            required
          />
        </div>
      )}
      {teamsMayUse && (
        <Label className="font-normal">
          <Switch label="Teams may use it" checked={forTeams} onChange={setForTeams} />
          <span>Teams may use it in their review models and security scan models. Its key then pays for their reviews.</span>
        </Label>
      )}
      {refusal !== "" && <ErrorBox error={new ApiError(0, refusal)} />}
      {add.isError && <ErrorBox error={add.error} />}
    </div>
  );
  // The save bar at the foot of the form: Test on the left, then the note,
  // Cancel and Add model on the right. A test's result goes under the bar.
  const foot = (
    <div className="bg-muted/40 flex flex-wrap items-center justify-end gap-2 border-t px-4 py-3">
      <ModelTestButton key={testRound} className="mr-auto" path={testPath} body={testBody} />
      {note && (
        <span className="text-muted-foreground min-w-0 flex-1 text-sm" role="status">
          {note}
        </span>
      )}
      {inCard && (
        <Button type="button" variant="outline" size="sm" disabled={add.isPending} onClick={onCancel}>
          Cancel
        </Button>
      )}
      <Button type="submit" size="sm" disabled={add.isPending}>
        Add model
      </Button>
    </div>
  );
  if (inCard) {
    return (
      <form className="border-t" aria-label="Add a model" onSubmit={submit}>
        <h3 className="m-0 px-4 pt-4 text-sm font-semibold">Add a model</h3>
        {body}
        {foot}
      </form>
    );
  }
  return (
    <form aria-label="Add a model" onSubmit={submit}>
      <Card className="mb-4 gap-0 overflow-hidden py-0">
        <CardHeader className="border-b pt-4">
          <CardTitle>Add a model</CardTitle>
        </CardHeader>
        {body}
        {foot}
      </Card>
    </form>
  );
}

// testKeyText and saveKeyText ask for the key again before the stored key
// would go to a new base URL.
const testKeyText = "Type the key again to test with a new base URL.";
const saveKeyText = "Type the key again to use a new base URL.";
// needKeyText asks for a key when an entry that had none gets one.
const needKeyText = "Type the API key, or tick This model needs no API key.";

// EditableModel is what EditModelForm changes of an entry.
export type EditableModel = {
  id: string;
  name: string;
  baseURL: string;
  contextWindow: number | null;
  maxOutput: number | null;
  compaction: boolean;
  key: SecretView;
  noKey: boolean;
};

// EditModelForm changes an entry's name, its base URL, its context window
// and max output and its compaction tick (each sent only when it changed)
// and, when typed, its key, with a PUT to path. The provider and model never
// change: another one is a new entry. Test sends the entry's id, the base
// URL and a typed key to testPath. The stored key never goes to a new base
// URL: with a changed one, Test and Save send nothing until the key is typed
// again. Ticked as needing no API key, the form hides the key and needs a
// base URL; Save then sends noKey, which deletes a stored key. Unticked on
// an entry with no key, Save needs a key typed.
export function EditModelForm({
  m,
  path,
  testPath,
  windowOff,
  compactionOff,
  onDone,
  onSaved,
}: {
  m: EditableModel;
  path: string;
  testPath: string;
  windowOff: string;
  compactionOff: string;
  onDone: () => void;
  onSaved: () => void;
}) {
  const write = useWrite();
  const [name, setName] = useState(m.name);
  const [baseURL, setBaseURL] = useState(m.baseURL);
  const [contextWindow, setContextWindow] = useState(m.contextWindow === null ? "" : String(m.contextWindow));
  const [maxOutput, setMaxOutput] = useState(m.maxOutput === null ? "" : String(m.maxOutput));
  const [refusal, setRefusal] = useState("");
  const [key, setKey] = useState("");
  const [noKey, setNoKey] = useState(m.noKey);
  const [compaction, setCompaction] = useState(m.compaction);
  // With a key stored, its input waits for Replace; with none, it is offered.
  const [replacing, setReplacing] = useState(false);
  const askKey = !m.key.set || replacing;
  const keyInput = useRef<HTMLInputElement>(null);
  // testRound starts the Test button again (no text, no old result, no key
  // held) when the key or the base URL changes: a result was for the old ones.
  const [testRound, setTestRound] = useState(0);
  const save = useMutation({
    mutationFn: (body: Record<string, string | number | boolean | null>) => write<unknown>("PUT", path, body),
    // The closure holds the key: drop it with the input, not after 5 minutes.
    gcTime: 0,
    onSuccess: () => {
      setKey("");
      onSaved();
      onDone();
    },
  });
  const typedKey = !noKey && askKey && key !== "";
  // newURL says the stored key would go to a new base URL: it needs the key
  // typed again. The key's input opens, as Replace opens it. An entry with
  // no key has none to send.
  const urlChanged = !sameBaseURL(baseURL, m.baseURL);
  const newURL = () => !noKey && !m.noKey && !typedKey && urlChanged;
  // needKey says the entry had no key and is no longer ticked: it needs one.
  const needKey = () => !noKey && m.noKey && !typedKey;
  // askAgain opens the key's input and puts the cursor in it. An input that
  // opens now takes the focus itself (autoFocus); one already open gets it here.
  const askAgain = () => {
    setReplacing(true);
    keyInput.current?.focus();
  };
  const testBody = () => {
    if (noKey) {
      if (baseURL.trim() === "") return noKeyURLText;
      return { id: m.id, baseURL: baseURL.trim(), noKey: true };
    }
    if (needKey()) return needKeyText;
    if (newURL()) {
      askAgain();
      return testKeyText;
    }
    return { id: m.id, baseURL: baseURL.trim(), ...(typedKey ? { apiKey: key } : {}) };
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const w = readWindow(contextWindow, maxOutput);
    setRefusal(typeof w === "string" ? w : "");
    if (typeof w === "string") return;
    if (noKey && baseURL.trim() === "") {
      setRefusal(noKeyURLText);
      return;
    }
    if (needKey()) {
      setRefusal(needKeyText);
      return;
    }
    if (newURL()) {
      askAgain();
      setRefusal(saveKeyText);
      return;
    }
    // An empty base URL clears it; a key goes only when one was typed. A
    // context window or max output goes only when it changed, as null when
    // it was emptied.
    save.mutate({
      name: name.trim(),
      baseURL: baseURL.trim(),
      ...(w.contextWindow !== m.contextWindow ? { contextWindow: w.contextWindow } : {}),
      ...(w.maxOutput !== m.maxOutput ? { maxOutput: w.maxOutput } : {}),
      ...(compaction !== m.compaction ? { compaction } : {}),
      // noKey goes only when it changed: it deletes a stored key.
      ...(noKey && !m.noKey ? { noKey: true } : {}),
      ...(typedKey ? { apiKey: key } : {}),
    });
  };
  const id = `model-${m.id}`;
  return (
    <form className="grid gap-3" aria-label={`Edit ${m.name}`} onSubmit={submit}>
      <div className="grid gap-2">
        <Label htmlFor={`${id}-name`}>Name</Label>
        <Input
          id={`${id}-name`}
          type="text"
          {...noFill}
          spellCheck={false}
          maxLength={64}
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
        />
      </div>
      <div className="grid gap-2">
        <Label htmlFor={`${id}-base-url`}>Base URL</Label>
        <Input
          id={`${id}-base-url`}
          type="text"
          {...noFill}
          spellCheck={false}
          placeholder={noKey ? "" : "the provider's own"}
          value={baseURL}
          onChange={(e) => {
            setBaseURL(e.target.value);
            setTestRound((n) => n + 1);
          }}
          required={noKey}
        />
        <div className={hint}>{noKey ? noKeyURLHelp : baseURLHelp}</div>
      </div>
      <WindowFields
        id={id}
        contextWindow={contextWindow}
        maxOutput={maxOutput}
        onContextWindow={setContextWindow}
        onMaxOutput={setMaxOutput}
        windowOff={windowOff}
      />
      <CompactionBox id={`${id}-compaction`} checked={compaction} onChange={setCompaction} off={compactionOff} />
      <NoKeyBox
        id={`${id}-no-key`}
        checked={noKey}
        onChange={(on) => {
          setNoKey(on);
          if (on) setKey("");
          if (refusal === needKeyText || refusal === noKeyURLText) setRefusal("");
          setTestRound((n) => n + 1);
        }}
      />
      {!noKey && (
        <div className="grid justify-items-start gap-2">
          <div className="text-sm font-medium">API key</div>
          <div className={hint}>{m.key.set && urlChanged && !typedKey ? "Set · a new base URL needs the key typed again" : secretText(m.key)}</div>
          {askKey ? (
            <Input
              type="password"
              aria-label="New API key"
              ref={keyInput}
              // Opened by Replace or by a new base URL: the key is typed next.
              autoFocus={replacing}
              {...secretFill}
              spellCheck={false}
              value={key}
              onChange={(e) => {
                setKey(e.target.value);
                setTestRound((n) => n + 1);
                if (refusal === saveKeyText || refusal === needKeyText) setRefusal("");
              }}
            />
          ) : (
            <Button type="button" variant="outline" size="sm" onClick={() => setReplacing(true)}>
              Replace
            </Button>
          )}
        </div>
      )}
      {noKey && m.key.set && <div className={hint}>Saving deletes the stored key.</div>}
      {refusal !== "" && <ErrorBox error={new ApiError(0, refusal)} />}
      {save.isError && <ErrorBox error={save.error} />}
      {/* Test on the left, Cancel and Save on the right; a test's result goes under them. */}
      <div className="flex flex-wrap justify-end gap-2">
        <ModelTestButton key={testRound} className="mr-auto" path={testPath} body={testBody} />
        <Button type="button" variant="outline" size="sm" disabled={save.isPending} onClick={onDone}>
          Cancel
        </Button>
        <Button type="submit" size="sm" disabled={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  );
}
