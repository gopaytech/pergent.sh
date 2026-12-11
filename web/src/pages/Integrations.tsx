import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type FormEvent } from "react";

import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardAction, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";

import {
  api,
  type Approver,
  type InstanceAdminView,
  type Platform,
  type SignInAdminView,
  type SignInBody,
  type SignInMode,
} from "../api";
import JWTProvidersEditor, {
  JWTProviderList,
  TestResult,
  emptyProvider,
  shownEdit,
  tidyProvider,
  useSignInTest,
  type ProviderEdit,
  type ProviderRow,
} from "../JWTProviders";
import { useWrite } from "../layout/write";
import { QuotaLine, parseQuota, quotaProblem, quotaText } from "../quota";
import { CopyButton, ErrorBox, Loading, PageHeader, Pill, noFill, platformName, secretFill, secretText } from "../ui";
import { useUnsavedGuard } from "../unsaved";

// hint is the look of the line of help under a field.
const hint = "text-muted-foreground text-sm";

// Integrations is, for admins, the instances pergent.sh reviews on (they add,
// change and remove those kept in the dashboard) and how people sign in.
export default function Integrations() {
  return <Instances />;
}

// approverWords says who approves, for a card.
function approverWords(approver: Approver): string {
  switch (approver) {
    case "review_app":
      return "Approves with the review App";
    case "review_bot":
      return "Approves with the review bot";
    case "app":
      return "Approves with the approve App";
    default:
      return "Approves with a bot user's token";
  }
}

// secretOrder is the order a card lists the secrets an instance takes, and
// secretLabels what each is called.
const secretOrder = [
  "review_token",
  "approve_token",
  "review_app_key",
  "approve_app_key",
  "webhook_secret",
];
const secretLabels: Record<string, string> = {
  review_token: "Review token",
  approve_token: "Approve token",
  review_app_key: "Review App private key",
  approve_app_key: "Approve App private key",
  webhook_secret: "Webhook secret",
};
const isKey = (field: string) => field.endsWith("_app_key");

// normalizePEM puts a pasted PEM key back in lines. A password input is one
// line: the browser turns the key's line breaks into spaces or drops them,
// and the server, which wants the PEM's own lines, would refuse it.
function normalizePEM(text: string): string {
  const m = /^\s*(-----BEGIN [A-Z0-9 ]+-----)([\s\S]*?)(-----END [A-Z0-9 ]+-----)\s*$/.exec(text);
  if (!m) return text;
  const lines = m[2].replace(/\s+/g, "").match(/.{1,64}/g) ?? [];
  return `${m[1]}\n${lines.join("\n")}\n${m[3]}\n`;
}

// secretValue is what is sent for a secret typed into field.
const secretValue = (field: string, text: string) => (isKey(field) ? normalizePEM(text) : text);

// removingPoll is how often the list is read while an instance is being
// removed, in ms: the server takes the webhooks off and deletes it within a
// minute or so.
const removingPoll = 3000;

function Instances() {
  const [adding, setAdding] = useState<Platform | null>(null);
  const list = useQuery({
    queryKey: ["admin-instances"],
    queryFn: () => api.get<InstanceAdminView[]>("/api/admin/instances"),
    refetchInterval: (q) => (q.state.data?.some((i) => i.removing) ? removingPoll : false),
  });
  return (
    <div className="max-w-[1100px]">
      <PageHeader
        title="Integrations"
        description="The GitLab and GitHub instances pergent.sh reviews on, and how people sign in. Secrets are write-only: once saved they are never shown."
        actions={
          <>
            <Button type="button" variant="outline" size="sm" onClick={() => setAdding(adding === "gitlab" ? null : "gitlab")}>
              Add GitLab instance
            </Button>
            <Button type="button" variant="outline" size="sm" onClick={() => setAdding(adding === "github" ? null : "github")}>
              Add GitHub instance
            </Button>
          </>
        }
      />
      {adding && <AddInstance key={adding} platform={adding} onClose={() => setAdding(null)} />}
      {list.isPending && <Loading />}
      {list.isError && <ErrorBox error={list.error} />}
      {list.isSuccess &&
        (list.data.length === 0 ? (
          <Card className="text-muted-foreground mb-4 px-4 py-8 text-center text-sm">No instance yet. Add a GitLab or GitHub instance to start.</Card>
        ) : (
          list.data.map((inst) => <InstanceCard key={inst.name} inst={inst} />)
        ))}
      <SignInSection />
    </div>
  );
}

// useChange returns the mutation that changes an instance of the dashboard:
// body is {secrets}.
function useChange(name: string, onDone: () => void) {
  const client = useQueryClient();
  const write = useWrite();
  return useMutation({
    mutationFn: (body: { secrets: Record<string, string> }) =>
      write<InstanceAdminView>("PUT", `/api/admin/instances/${encodeURIComponent(name)}`, body),
    // The closure holds a secret: drop it with the input, not after 5 minutes.
    gcTime: 0,
    onSuccess: () => {
      onDone();
      return client.invalidateQueries({ queryKey: ["admin-instances"] });
    },
  });
}

function InstanceCard({ inst }: { inst: InstanceAdminView }) {
  const client = useQueryClient();
  const write = useWrite();
  const config = inst.source === "config";
  const locked = config || inst.removing;
  const remove = useMutation({
    mutationFn: () => write<{ status: string }>("DELETE", `/api/admin/instances/${encodeURIComponent(inst.name)}`),
    onSuccess: () => client.invalidateQueries({ queryKey: ["admin-instances"] }),
  });
  const confirmRemove = () => {
    if (
      window.confirm(
        `Remove ${inst.name}? Its repositories are switched off, and its secrets are deleted.`,
      )
    ) {
      remove.mutate();
    }
  };
  const platform = platformName(inst.platform);
  const fields = secretOrder.filter((f) => f in inst.secrets);
  return (
    <Card role="region" className="mb-4 gap-0 overflow-hidden py-0" aria-label={`${platform} · ${inst.name}`}>
      <CardHeader className="border-b pt-4">
        <CardTitle>
          {platform} · {inst.name}
        </CardTitle>
        {(config || inst.removing) && (
          <CardAction className="flex gap-2">
            {config && <Badge variant="grey">config</Badge>}
            {inst.removing && <Pill tone="warn">removing</Pill>}
          </CardAction>
        )}
      </CardHeader>
      <div className="grid gap-3 px-4 py-4 text-sm">
        {inst.platform === "gitlab" ? (
          <div>Address: {inst.url}</div>
        ) : (
          <>
            <div>API address: {inst.apiURL}</div>
            <div>Review App ID: {inst.reviewAppID}</div>
            {inst.approver === "app" && <div>Approve App ID: {inst.approveAppID}</div>}
          </>
        )}
        <WebhookURL inst={inst} />
        <div>{approverWords(inst.approver)}</div>
        <TrustMode inst={inst} locked={locked} />
        <TeamsOnboard inst={inst} locked={locked} />
        <TokenQuota key={String(inst.monthlyTokenQuota)} inst={inst} locked={locked} />
        {config && <div className={hint}>This instance is managed by the config file; change it there.</div>}
      </div>
      {fields.map((f) => (
        <SecretRow
          key={f}
          inst={inst}
          field={f}
          // pergent.sh generates a GitLab webhook secret; it can't be replaced.
          locked={locked || (inst.platform === "gitlab" && f === "webhook_secret")}
        />
      ))}
      {remove.isError && (
        <div className="px-4 pb-4">
          <ErrorBox error={remove.error} />
        </div>
      )}
      {!locked && (
        <div className="flex justify-end border-t px-4 py-3">
          <Button type="button" variant="destructive-outline" size="sm" disabled={remove.isPending} onClick={confirmRemove}>
            Remove
          </Button>
        </div>
      )}
    </Card>
  );
}

// TrustMode is the instance's trusted-authors default: whether its
// repositories review only trusted authors without someone starting it.
function TrustMode({ inst, locked }: { inst: InstanceAdminView; locked: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  const id = useId();
  const change = useMutation({
    mutationFn: (mode: string) => write<void>("PUT", `/api/admin/instances/${encodeURIComponent(inst.name)}/trusted-authors`, { mode }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["admin-instances"] }),
  });
  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Label htmlFor={id} className="font-normal">
          Trusted authors only
        </Label>
        <NativeSelect
          id={id}
          className="w-auto"
          aria-label="Trusted authors only"
          value={inst.trustedAuthorsOnly}
          disabled={locked || change.isPending}
          onChange={(e) => change.mutate(e.target.value)}
        >
          <option value="follow_visibility">follow visibility (on for public repositories)</option>
          <option value="on">on</option>
          <option value="off">off (trust every author)</option>
        </NativeSelect>
      </div>
      {change.isError && <ErrorBox error={change.error} />}
    </div>
  );
}

// TeamsOnboard is the instance's switch for teams: with it on, maintainers of
// any team switch on repositories the review bot reaches and own them. A
// config instance shows the config's value, read-only.
function TeamsOnboard({ inst, locked }: { inst: InstanceAdminView; locked: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  const change = useMutation({
    mutationFn: (on: boolean) => write<void>("PUT", `/api/admin/instances/${encodeURIComponent(inst.name)}/teams-onboard`, { on }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["admin-instances"] }),
  });
  return (
    <div className="grid gap-1.5">
      <Label className="font-normal">
        <input
          type="checkbox"
          className="accent-primary size-4"
          checked={inst.teamsMayOnboard}
          disabled={locked || change.isPending}
          onChange={(e) => change.mutate(e.target.checked)}
        />{" "}
        Teams may onboard repositories
      </Label>
      <div className={hint}>Maintainers of any team can switch on repositories the review bot reaches, and become their owner.</div>
      {change.isError && <ErrorBox error={change.error} />}
    </div>
  );
}

// TokenQuota is the instance's tokens per UTC month, with what its
// repositories used so far. Empty: no quota.
function TokenQuota({ inst, locked }: { inst: InstanceAdminView; locked: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  const [text, setText] = useState(quotaText(inst.monthlyTokenQuota));
  const [problem, setProblem] = useState("");
  const change = useMutation({
    mutationFn: (monthlyTokenQuota: number | null) =>
      write<void>("PUT", `/api/admin/instances/${encodeURIComponent(inst.name)}/token-quota`, { monthlyTokenQuota }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["admin-instances"] }),
  });
  const save = () => {
    const quota = parseQuota(text);
    if (quota === undefined) {
      setProblem(quotaProblem);
      return;
    }
    setProblem("");
    change.mutate(quota);
  };
  // Save waits for a change; Enter in the input saves too, as for a model limit.
  const changed = text.trim() !== quotaText(inst.monthlyTokenQuota);
  return (
    <div className="grid gap-1.5">
      <QuotaLine ariaLabel="Instance token quota" use={{ used: inst.tokensThisMonth, limit: inst.monthlyTokenQuota }} />
      <div className="text-sm font-medium">Monthly token quota</div>
      <div className="flex items-center gap-2">
        <Input
          className="max-w-48"
          type="text"
          inputMode="numeric"
          aria-label="Monthly token quota"
          placeholder="no quota"
          value={text}
          disabled={locked}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              if (changed && !locked) save();
            }
          }}
        />
        {!locked && (
          <Button type="button" variant="outline" size="sm" disabled={change.isPending || !changed} onClick={save}>
            Save
          </Button>
        )}
      </div>
      <div className={hint}>Tokens per calendar month (UTC): input, cache read, cache write, output and reasoning. Empty: no quota.</div>
      {problem && <div className="text-bad text-sm">{problem}</div>}
      {change.isError && <ErrorBox error={change.error} />}
    </div>
  );
}

// code is the look of an address to copy.
const code = "bg-muted rounded px-1.5 py-0.5 font-mono text-xs [overflow-wrap:anywhere]";

function WebhookURL({ inst }: { inst: InstanceAdminView }) {
  return (
    <div className="grid gap-1">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        Webhook URL: <code className={code}>{inst.webhookURL}</code> <CopyButton text={inst.webhookURL} what="webhook URL" />
      </div>
      <div className={hint}>
        {inst.platform === "gitlab" ? "pergent.sh sets this on each project." : "Set this on the review App."}
      </div>
    </div>
  );
}

function SecretRow({ inst, field, locked }: { inst: InstanceAdminView; field: string; locked: boolean }) {
  const label = secretLabels[field] ?? field;
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState("");
  const close = () => {
    setOpen(false);
    setValue("");
  };
  const change = useChange(inst.name, close);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    change.mutate({ secrets: { [field]: secretValue(field, value) } });
  };
  return (
    <div className="flex flex-wrap items-center gap-3 border-t px-4 py-3" role="group" aria-label={label}>
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium">{label}</div>
        <div className={hint}>{secretText(inst.secrets[field])}</div>
      </div>
      {!locked && !open && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            change.reset();
            setOpen(true);
          }}
        >
          Replace
        </Button>
      )}
      {open && (
        <form className="flex flex-wrap items-center gap-2" onSubmit={submit}>
          <Input
            className="w-64 max-w-full"
            type="password"
            aria-label={`New ${label}`}
            {...secretFill}
            spellCheck={false}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            required
          />
          <Button type="submit" size="sm" disabled={change.isPending}>
            Save
          </Button>
          <Button type="button" variant="outline" size="sm" onClick={close}>
            Cancel
          </Button>
        </form>
      )}
      {change.isError && (
        <div className="basis-full">
          <ErrorBox error={change.error} />
        </div>
      )}
    </div>
  );
}

// --- adding an instance ---

function Field({
  d,
  set,
  name,
  label,
  secret,
  type = "text",
  help,
  required,
}: {
  d: Record<string, string>;
  set: (k: string, v: string) => void;
  name: string;
  label: string;
  secret?: boolean;
  type?: "text" | "number";
  help?: string;
  required?: boolean;
}) {
  const id = `add-${name}`;
  return (
    <div className="grid gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        // A secret is typed into a password input that never prefills.
        type={secret ? "password" : type}
        {...(secret ? secretFill : noFill)}
        autoCapitalize="none"
        spellCheck={false}
        value={d[name] ?? ""}
        onChange={(e) => set(name, e.target.value)}
        required={required}
      />
      {help && <div className={hint}>{help}</div>}
    </div>
  );
}

function AddInstance({ platform, onClose }: { platform: Platform; onClose: () => void }) {
  const client = useQueryClient();
  const write = useWrite();
  const [d, setD] = useState<Record<string, string>>({});
  const set = (k: string, v: string) => setD((old) => ({ ...old, [k]: v }));
  const [problem, setProblem] = useState("");
  const add = useMutation({
    mutationFn: (body: unknown) => write<InstanceAdminView>("POST", "/api/admin/instances", body),
    // The closure holds the secrets: drop it with the form.
    gcTime: 0,
    onSuccess: () => {
      onClose();
      return client.invalidateQueries({ queryKey: ["admin-instances"] });
    },
  });
  const github = platform === "github";
  // Who approves decides the Approve fields: only the chosen kind's are
  // shown and sent.
  const approveWith: Approver = (d.approveWith as Approver | undefined) ?? (github ? "review_app" : "token");
  const v = (k: string) => (d[k] ?? "").trim();

  const submit = (e: FormEvent) => {
    e.preventDefault();
    // The webhook secret of a GitLab instance is generated by the server.
    const typed: Record<string, string> = github
      ? {
          review_app_key: d.review_app_key ?? "",
          ...(approveWith === "app" ? { approve_app_key: d.approve_app_key ?? "" } : {}),
          ...(approveWith === "token" ? { approve_token: d.approve_token ?? "" } : {}),
          webhook_secret: d.webhook_secret ?? "",
        }
      : {
          review_token: d.review_token ?? "",
          ...(approveWith === "token" ? { approve_token: d.approve_token ?? "" } : {}),
        };
    const secrets: Record<string, string> = {};
    for (const [field, text] of Object.entries(typed)) {
      if (text.trim() !== "") secrets[field] = secretValue(field, text);
    }
    if (github) {
      const reviewAppID = Number(v("reviewAppID"));
      // The server reads the approve App ID: the review App's own is the
      // review App approving, 0 a bot user's token.
      let approveAppID = reviewAppID;
      if (approveWith === "token") approveAppID = 0;
      if (approveWith === "app") approveAppID = Number(v("approveAppID"));
      if (v("reviewAppID") === "" || !Number.isInteger(reviewAppID) || !Number.isInteger(approveAppID)) {
        setProblem("The App IDs are whole numbers.");
        return;
      }
      if (approveWith === "app" && (v("approveAppID") === "" || approveAppID <= 0)) {
        setProblem("The approve App ID is a whole number above 0.");
        return;
      }
      if (approveWith === "app" && approveAppID === reviewAppID) {
        setProblem("The approve App must be a different App from the review App. To use one App, approve with the review App.");
        return;
      }
      setProblem("");
      add.mutate({
        name: v("name"),
        platform,
        apiURL: v("apiURL"),
        reviewAppID,
        approveAppID,
        secrets,
      });
      return;
    }
    setProblem("");
    add.mutate({
      name: v("name"),
      platform,
      url: v("url"),
      ...(approveWith === "review_bot" ? { approveWithReviewBot: true } : {}),
      secrets,
    });
  };

  const title = `Add ${platformName(platform)} instance`;
  return (
    <form aria-label={title} onSubmit={submit}>
      <Card className="mb-4 gap-4 px-4 py-4">
        <CardTitle>{title}</CardTitle>
        <Field
          d={d}
          set={set}
          name="name"
          label="Name"
          required
          help={'1 to 63 lowercase letters, digits or "-". It can\'t change.'}
        />
        {github ? (
          <>
            <Field d={d} set={set} name="apiURL" label="API address" required help="The https address of the GitHub API." />
            <Field d={d} set={set} name="reviewAppID" label="Review App ID" type="number" required />
            <Field d={d} set={set} name="review_app_key" label="Review App private key" secret required />
            <div className="grid gap-2">
              <Label htmlFor="add-approveWith">Approve with</Label>
              <NativeSelect id="add-approveWith" value={approveWith} onChange={(e) => set("approveWith", e.target.value)}>
                <option value="review_app">The review App (one App)</option>
                <option value="app">A separate approve App</option>
                <option value="token">A bot user's token</option>
              </NativeSelect>
              <div className={hint}>
                One App is the simplest: it then needs the Pull requests: write permission. A separate App or a bot user keeps the
                identity that writes the review from being the one that approves it.
              </div>
            </div>
            {approveWith === "app" && (
              <>
                <Field d={d} set={set} name="approveAppID" label="Approve App ID" type="number" required />
                <Field d={d} set={set} name="approve_app_key" label="Approve App private key" secret required />
              </>
            )}
            {approveWith === "token" && (
              <Field d={d} set={set} name="approve_token" label="Approve token" secret required />
            )}
            <Field d={d} set={set} name="webhook_secret" label="Webhook secret" secret required />
          </>
        ) : (
          <>
            <Field d={d} set={set} name="url" label="Address" required help="The https address of the GitLab server." />
            <Field d={d} set={set} name="review_token" label="Review token" secret required />
            <div className="grid gap-2">
              <Label htmlFor="add-approveWith">Approve with</Label>
              <NativeSelect id="add-approveWith" value={approveWith} onChange={(e) => set("approveWith", e.target.value)}>
                <option value="token">A separate approve bot</option>
                <option value="review_bot">The review bot (one user)</option>
              </NativeSelect>
              <div className={hint}>
                A separate user keeps the account that writes the review from being the one that approves it. This can't change
                once the instance is added.
              </div>
            </div>
            {approveWith === "token" && (
              <Field d={d} set={set} name="approve_token" label="Approve token" secret required />
            )}
          </>
        )}
        {problem && <Alert variant="destructive">{problem}</Alert>}
        {add.isError && <ErrorBox error={add.error} />}
        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" disabled={add.isPending}>
            {add.isPending ? "Checking…" : "Add"}
          </Button>
        </div>
      </Card>
    </form>
  );
}

// --- sign-in ---

// SignInForm is what the Sign-in section edits. The lists are one entry per
// line; the client secret is only what has been typed, never what is stored.
// label and issuer are OIDC's; providers are JWT's, kept while another mode
// is chosen.
type SignInForm = {
  mode: SignInMode;
  label: string;
  issuer: string;
  clientID: string;
  clientSecret: string;
  providers: ProviderRow[];
  domains: string;
  emails: string;
};

const formOf = (v: SignInAdminView): SignInForm => ({
  mode: v.mode,
  label: v.label,
  issuer: v.issuer,
  clientID: v.clientID,
  clientSecret: "",
  providers: v.providers.map((p, id) => ({ id, p })),
  domains: v.allowedDomains.join("\n"),
  emails: v.allowedEmails.join("\n"),
});

// lines is the entries of a list typed one per line (commas work too).
const lines = (text: string) =>
  text
    .split(/[\n,]/)
    .map((t) => t.trim())
    .filter((t) => t !== "");

// bodyOf is what is saved: only the fields of the chosen mode, the rest
// cleared. A secret goes only when one was typed; left out, the stored one is
// kept.
function bodyOf(f: SignInForm): SignInBody {
  const oidc = f.mode === "oidc";
  const jwt = f.mode === "jwt";
  return {
    mode: f.mode,
    label: oidc ? f.label.trim() : "",
    issuer: oidc ? f.issuer.trim() : "",
    clientID: oidc ? f.clientID.trim() : "",
    providers: jwt ? f.providers.map((r) => tidyProvider(r.p)) : [],
    allowedDomains: lines(f.domains),
    allowedEmails: lines(f.emails),
    ...(oidc && f.clientSecret !== "" ? { clientSecret: f.clientSecret } : {}),
  };
}

const modeNames: Record<SignInMode, string> = { "": "Not set up", oidc: "OIDC", jwt: "JWT from a proxy" };

// SignInSection is how people other than local admins sign in. Read-only when
// the config file sets it.
function SignInSection() {
  // Kept here, not in the editor: a saved answer that changes the settings
  // starts the editor again, which would lose it.
  const [saved, setSaved] = useState(false);
  const current = useQuery({ queryKey: ["admin-sign-in"], queryFn: () => api.get<SignInAdminView>("/api/admin/sign-in") });
  return (
    <Card role="region" className="mb-4 gap-0 overflow-hidden py-0" aria-label="Sign-in">
      <CardHeader className="border-b pt-4">
        <CardTitle>Sign-in</CardTitle>
        {current.isSuccess && current.data.source === "config" && (
          <CardAction>
            <Badge variant="grey">config</Badge>
          </CardAction>
        )}
      </CardHeader>
      {current.isPending && <Loading />}
      {current.isError && (
        <div className="p-4">
          <ErrorBox error={current.error} />
        </div>
      )}
      {current.isSuccess &&
        (current.data.editable ? (
          // A new answer starts the form again from it.
          <SignInEditor key={JSON.stringify(current.data)} current={current.data} setSaved={setSaved} />
        ) : (
          <SignInFacts v={current.data} />
        ))}
      {saved && (
        <div className="text-ok px-4 pb-4 text-sm" role="status">
          Saved.
        </div>
      )}
    </Card>
  );
}

// whoHeading is the heading over the allowed lists in jwt mode: they hold for
// every provider.
const whoHeading = <h3 className="text-sm font-semibold">Who may sign in (all providers)</h3>;

// SignInFacts shows sign-in set in the config file.
function SignInFacts({ v }: { v: SignInAdminView }) {
  const test = useSignInTest({});
  const list = (items: string[]) => (items.length === 0 ? "none" : items.join(", "));
  return (
    <div className="grid gap-2 p-4 text-sm">
      <div>Mode: {modeNames[v.mode]}</div>
      {v.mode === "oidc" && (
        <>
          <div>Label: {v.label}</div>
          <div>Issuer: {v.issuer}</div>
          <div>Client ID: {v.clientID}</div>
          <div>
            Client secret: <span>{secretText(v.clientSecret)}</span>
          </div>
          <CallbackURL url={v.callbackURL} />
        </>
      )}
      {v.mode === "jwt" && (
        <>
          <JWTProviderList providers={v.providers} />
          {whoHeading}
        </>
      )}
      <div>Allowed domains: {list(v.allowedDomains)}</div>
      <div>Allowed emails: {list(v.allowedEmails)}</div>
      <div className={hint}>Sign-in is managed by the config file; change it there.</div>
      {v.mode === "oidc" && (
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" size="sm" disabled={test.isPending} onClick={() => test.mutate()}>
            Test
          </Button>
          <span className={hint}>Reads {v.issuer}, the address set in the config file.</span>
        </div>
      )}
      <TestResult test={test} />
    </div>
  );
}

function CallbackURL({ url }: { url: string }) {
  return (
    <div>
      Redirect URI to register with the provider: <code className={code}>{url}</code>
    </div>
  );
}

function SignInEditor({ current, setSaved }: { current: SignInAdminView; setSaved: (saved: boolean) => void }) {
  const client = useQueryClient();
  const write = useWrite();
  const [f, setF] = useState<SignInForm>(() => formOf(current));
  // edit is the JWT provider open in its row, null for none.
  const [edit, setEdit] = useState<ProviderEdit | null>(null);
  const set = (k: "mode" | "label" | "issuer" | "clientID" | "clientSecret" | "domains" | "emails", v: string) =>
    setF((old) => ({ ...old, [k]: v }));
  const oidc = f.mode === "oidc";
  const jwt = f.mode === "jwt";
  // A new issuer never gets the stored secret: it has to be typed again.
  const issuerChanged = oidc && current.clientSecret.set && f.issuer.trim() !== current.issuer;
  const needsSecret = oidc && (!current.clientSecret.set || issuerChanged);
  const save = useMutation({
    mutationFn: (body: SignInBody) => write<SignInAdminView>("PUT", "/api/admin/sign-in", body),
    // The closure holds the secret: drop it with the input, not after 5 minutes.
    gcTime: 0,
    onMutate: () => setSaved(false),
    onSuccess: (saved) => {
      // The secret goes with the save, whether or not the form starts again.
      setF((old) => ({ ...old, clientSecret: "" }));
      client.setQueryData(["admin-sign-in"], saved);
      setSaved(true);
    },
  });
  const test = useSignInTest({ mode: f.mode, issuer: f.issuer.trim(), jwksURL: "" });
  // What the OIDC test reads: the typed issuer, or when it is blank the saved one.
  const typedTarget = f.issuer.trim();
  const savedTarget = current.issuer;
  // A provider still open in its row is not in the list yet: Done or Cancel
  // first.
  const open = jwt ? shownEdit(f.providers, edit) : null;
  const body = bodyOf(f);
  // Leaving asks while the form differs from what is saved, an open provider
  // with changes included.
  const editChanged =
    jwt && edit !== null && JSON.stringify(edit.p) !== JSON.stringify(f.providers.find((r) => r.id === edit.at)?.p ?? emptyProvider);
  useUnsavedGuard(JSON.stringify(body) !== JSON.stringify(bodyOf(formOf(current))) || editChanged);
  // A new mode or issuer ends every SSO session: say so once more, as a
  // question, before it happens.
  const endsSessions = current.mode !== "" && (body.mode !== current.mode || body.issuer !== current.issuer);
  // In jwt mode on both sides, only the sessions of a removed issuer end. A
  // list kept from an earlier jwt mode has no sessions left to end.
  const endsSomeSessions =
    !endsSessions && jwt && current.mode === "jwt" && current.providers.some((old) => !body.providers.some((p) => p.issuer === old.issuer));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (open !== null) return;
    if (endsSessions) {
      const question =
        body.mode === ""
          ? "Turn SSO sign-in off? Every SSO session ends, yours too if you signed in that way, and only local admins can sign in."
          : `Change the sign-in ${body.mode !== current.mode ? "mode" : "issuer"}? Every SSO session ends, yours too if you signed in that way.`;
      if (!window.confirm(question)) return;
    }
    save.mutate(body);
  };
  const field = (k: "label" | "issuer" | "clientID", label: string, help?: string) => (
    <div className="grid gap-2">
      <Label htmlFor={`signin-${k}`}>{label}</Label>
      <Input
        id={`signin-${k}`}
        type="text"
        {...noFill}
        autoCapitalize="none"
        spellCheck={false}
        value={f[k]}
        onChange={(e) => set(k, e.target.value)}
      />
      {help && <div className={hint}>{help}</div>}
    </div>
  );
  return (
    <form className="grid gap-4 p-4 text-sm" onSubmit={submit}>
      <div className="grid gap-2">
        <Label htmlFor="signin-mode">Mode</Label>
        <NativeSelect id="signin-mode" value={f.mode} onChange={(e) => set("mode", e.target.value)}>
          {(Object.keys(modeNames) as SignInMode[]).map((m) => (
            <option key={m} value={m}>
              {modeNames[m]}
            </option>
          ))}
        </NativeSelect>
        {f.mode === "" && (
          <div className={hint}>Only local admins can sign in. Choose OIDC, or JWT if a proxy in front of pergent.sh signs people in.</div>
        )}
      </div>
      {oidc && (
        <>
          {field("label", "Label", "The name on the sign-in button, such as Google.")}
          {field("issuer", "Issuer", "An https address. For Google Workspace: https://accounts.google.com")}
          {field("clientID", "Client ID")}
          <div className="grid gap-2">
            <Label htmlFor="signin-secret">Client secret</Label>
            <Input
              id="signin-secret"
              type="password"
              {...secretFill}
              spellCheck={false}
              value={f.clientSecret}
              required={needsSecret}
              onChange={(e) => set("clientSecret", e.target.value)}
            />
            <div className={hint}>
              <span>{secretText(current.clientSecret)}</span>. It is never shown; leave it empty to keep it.
            </div>
            {issuerChanged && (
              <div className="text-warn text-sm" role="note">
                You changed the issuer. Enter the client secret again: a stored secret is never sent to a new issuer.
              </div>
            )}
          </div>
          <CallbackURL url={current.callbackURL} />
        </>
      )}
      {jwt && (
        <>
          <JWTProvidersEditor
            rows={f.providers}
            onRows={(providers) => setF((old) => ({ ...old, providers }))}
            edit={edit}
            onEdit={setEdit}
          />
          {whoHeading}
        </>
      )}
      {(oidc || jwt) && (
        <>
          <div className="grid gap-2">
            <Label htmlFor="signin-domains">Allowed domains</Label>
            <Textarea
              id="signin-domains"
              rows={3}
              spellCheck={false}
              autoCapitalize="none"
              value={f.domains}
              onChange={(e) => set("domains", e.target.value)}
            />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="signin-emails">Allowed emails</Label>
            <Textarea
              id="signin-emails"
              rows={3}
              spellCheck={false}
              autoCapitalize="none"
              value={f.emails}
              onChange={(e) => set("emails", e.target.value)}
            />
            <div className={hint}>
              One per line. A person on either list can sign in. With both empty only people added under Users can. Someone on no
              team sees nothing.
            </div>
          </div>
        </>
      )}
      {endsSessions && (
        <div className="text-warn text-sm">Saving this mode or issuer ends every SSO session, yours too if you signed in that way.</div>
      )}
      {endsSomeSessions && (
        <div className="text-warn text-sm">Saving ends the sessions that came through a removed provider or an old issuer.</div>
      )}
      {save.isError && <ErrorBox error={save.error} />}
      {oidc && <TestResult test={test} />}
      {open !== null && <div className={hint}>Click Done or Cancel on the open provider before you save.</div>}
      <div className="flex justify-end gap-2">
        {oidc && (
          <Button
            type="button"
            variant="outline"
            disabled={test.isPending || (typedTarget === "" && savedTarget === "")}
            onClick={() => test.mutate()}
          >
            Test
          </Button>
        )}
        <Button type="submit" disabled={save.isPending || open !== null}>
          Save
        </Button>
      </div>
      {oidc && (
        <div className={hint}>
          {typedTarget !== ""
            ? `Test reads ${typedTarget}.`
            : savedTarget !== ""
              ? `The address above is empty, so Test reads the saved one: ${savedTarget}.`
              : "Enter the issuer to test it."}
        </div>
      )}
    </form>
  );
}
