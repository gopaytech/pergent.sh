import { useMutation } from "@tanstack/react-query";
import { useId, type ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

import type { JWTProviderView } from "./api";
import { useWrite } from "./layout/write";
import { ErrorBox, noFill } from "./ui";

// hint is the look of the line of help under a field.
const hint = "text-muted-foreground text-sm";
const code = "bg-muted rounded px-1.5 py-0.5 font-mono text-xs [overflow-wrap:anywhere]";
const heading = "text-sm font-semibold";

// The most JWT providers sign-in takes; the server refuses an 11th.
export const maxJWTProviders = 10;

// ProviderRow is one provider in the form. id is the form's own, not sent: a
// row keeps its test result when a row above it is removed.
export type ProviderRow = { id: number; p: JWTProviderView };

// ProviderEdit is the provider open for editing: the row with id at, or a new
// one, with the fields as typed so far.
export type ProviderEdit = { at: number | "new"; p: JWTProviderView };

export const emptyProvider: JWTProviderView = { label: "", header: "", issuer: "", audience: "", jwksURL: "", emailClaim: "" };

// shownEdit is the provider open in the editor: edit, or a new one while the
// list is empty.
export const shownEdit = (rows: ProviderRow[], edit: ProviderEdit | null): ProviderEdit | null =>
  edit ?? (rows.length === 0 ? { at: "new", p: emptyProvider } : null);

// tidyProvider is p as it is sent: every field trimmed.
export const tidyProvider = (p: JWTProviderView): JWTProviderView => ({
  label: p.label.trim(),
  header: p.header.trim(),
  issuer: p.issuer.trim(),
  audience: p.audience.trim(),
  jwksURL: p.jwksURL.trim(),
  emailClaim: p.emailClaim.trim(),
});

// useSignInTest is a test button: the body names what to test, {} the saved
// settings. The answer is only whether it worked.
export function useSignInTest(body: { mode?: string; issuer?: string; jwksURL?: string }) {
  const write = useWrite();
  return useMutation({ mutationFn: () => write<{ ok: boolean }>("POST", "/api/admin/sign-in/test", body) });
}

export function TestResult({ test }: { test: ReturnType<typeof useSignInTest> }) {
  return (
    <>
      {test.isError && <ErrorBox error={test.error} />}
      {test.isSuccess && (
        <div role="status" className={test.data.ok ? "text-ok text-sm" : "text-bad text-sm"}>
          {test.data.ok ? "It worked." : "It did not work."}
        </div>
      )}
    </>
  );
}

// ProviderItem is one provider in the list: label, issuer and header, the
// rest on a line below, then Test and the actions given. Test reads this
// provider's key set.
function ProviderItem({ p, actions }: { p: JWTProviderView; actions?: ReactNode }) {
  const jwksURL = p.jwksURL.trim();
  const test = useSignInTest({ mode: "jwt", jwksURL });
  return (
    <li className="grid gap-1 rounded-md border px-3 py-2">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="font-medium">{p.label}</span>
        <span className="[overflow-wrap:anywhere]">{p.issuer}</span>
        <code className={code}>{p.header}</code>
        <span className="ml-auto flex gap-2">
          <Button type="button" variant="outline" size="sm" disabled={test.isPending || jwksURL === ""} onClick={() => test.mutate()}>
            Test
          </Button>
          {actions}
        </span>
      </div>
      <div className={`${hint} [overflow-wrap:anywhere]`}>
        Audience: {p.audience} · JWKS URL: {p.jwksURL} · Email claim: {p.emailClaim}
      </div>
      <TestResult test={test} />
    </li>
  );
}

// JWTProviderList is the providers set in the config file: read-only, with
// Test on each row.
export function JWTProviderList({ providers }: { providers: JWTProviderView[] }) {
  return (
    <div className="grid gap-2">
      <h3 className={heading}>Providers</h3>
      <ul aria-label="Providers" className="grid gap-2">
        {providers.map((p, i) => (
          <ProviderItem key={i} p={p} />
        ))}
      </ul>
    </div>
  );
}

// ProviderFields is the fields of one provider, open in its row, with Done
// and Cancel. Cancel is left out while the list is empty: jwt mode needs one.
function ProviderFields({
  edit,
  onEdit,
  onDone,
  onCancel,
}: {
  edit: ProviderEdit;
  onEdit: (p: JWTProviderView) => void;
  onDone: () => void;
  onCancel?: () => void;
}) {
  const uid = useId();
  const field = (k: keyof JWTProviderView, label: string, help: string) => (
    <div className="grid gap-2">
      <Label htmlFor={`${uid}-${k}`}>{label}</Label>
      <Input
        id={`${uid}-${k}`}
        type="text"
        {...noFill}
        autoCapitalize="none"
        spellCheck={false}
        value={edit.p[k]}
        onChange={(e) => onEdit({ ...edit.p, [k]: e.target.value })}
      />
      <div className={hint}>{help}</div>
    </div>
  );
  return (
    <li className="rounded-md border px-3 py-3">
      <div className="grid gap-4" role="group" aria-label={edit.at === "new" ? "New provider" : "Edit provider"}>
        {field("label", "Label", "The provider's name. It shows here and in the audit log.")}
        {field("header", "Header", "The request header that carries the token, such as X-Auth-Token.")}
        {field("issuer", "Issuer", "The token's iss, exactly. It need not be an address: behind Teleport it is the cluster name.")}
        {field("audience", "Audience", "A token meant for another app is refused.")}
        {field("jwksURL", "JWKS URL", "An https address.")}
        {field("emailClaim", "Email claim", "email when empty.")}
        <div className="flex justify-end gap-2">
          {onCancel && (
            <Button type="button" variant="outline" size="sm" onClick={onCancel}>
              Cancel
            </Button>
          )}
          <Button type="button" size="sm" onClick={onDone}>
            Done
          </Button>
        </div>
      </div>
    </li>
  );
}

// JWTProvidersEditor is the providers of jwt mode, one row each, in the order
// they were added. Add provider and Edit open the fields in the row; Done
// puts them in the list, which is saved with the rest of the form. While a
// provider is open the other rows can't be changed. With no provider yet the
// fields of the first one are open.
export default function JWTProvidersEditor({
  rows,
  onRows,
  edit,
  onEdit,
}: {
  rows: ProviderRow[];
  onRows: (rows: ProviderRow[]) => void;
  // edit is the open provider, null for none; the editor shows a new one
  // while rows is empty.
  edit: ProviderEdit | null;
  onEdit: (edit: ProviderEdit | null) => void;
}) {
  const open = shownEdit(rows, edit);
  const done = () => {
    if (open === null) return;
    if (open.at === "new") {
      const id = rows.reduce((max, r) => Math.max(max, r.id), -1) + 1;
      onRows([...rows, { id, p: open.p }]);
    } else {
      onRows(rows.map((r) => (r.id === open.at ? { id: r.id, p: open.p } : r)));
    }
    onEdit(null);
  };
  const fields = (e: ProviderEdit) => (
    <ProviderFields
      key={String(e.at)}
      edit={e}
      onEdit={(p) => onEdit({ at: e.at, p })}
      onDone={done}
      onCancel={rows.length === 0 ? undefined : () => onEdit(null)}
    />
  );
  return (
    <div className="grid gap-2">
      <div className="flex items-center justify-between gap-2">
        <h3 className={heading}>Providers</h3>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={open !== null || rows.length >= maxJWTProviders}
          onClick={() => onEdit({ at: "new", p: emptyProvider })}
        >
          Add provider
        </Button>
      </div>
      <ul aria-label="Providers" className="grid gap-2">
        {rows.map((r) =>
          open !== null && open.at === r.id ? (
            fields(open)
          ) : (
            // A new JWKS URL drops the last test result: it was about the old one.
            <ProviderItem
              key={`${r.id}:${r.p.jwksURL}`}
              p={r.p}
              actions={
                <>
                  <Button type="button" variant="outline" size="sm" disabled={open !== null} onClick={() => onEdit({ at: r.id, p: r.p })}>
                    Edit
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={open !== null || rows.length <= 1}
                    onClick={() => onRows(rows.filter((x) => x.id !== r.id))}
                  >
                    Remove
                  </Button>
                </>
              }
            />
          ),
        )}
        {open !== null && open.at === "new" && fields(open)}
      </ul>
      {rows.length >= maxJWTProviders && <div className={hint}>Sign-in takes at most {maxJWTProviders} providers.</div>}
    </div>
  );
}
