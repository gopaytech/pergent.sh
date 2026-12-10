import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect } from "@/components/ui/native-select";
import { cn } from "@/lib/utils";

import { api, type MemberRole, type TeamPageView, type UserView } from "../api";
import { ErrorBox, Loading } from "../ui";
import { useMemberWrite } from "./teamMembersWrite";

const memberRoles: MemberRole[] = ["viewer", "maintainer"];
const MAX_RESULTS = 10;

// row is one line of a list in a card: a person and what can be done to them.
const row = "flex flex-wrap items-center gap-3 border-b px-4 py-3 text-sm last:border-b-0";

// TeamMembers is the team page's Members tab: each member and role, and for
// a maintainer of the team or an admin a role select, Remove and Add by email,
// and for an admin also Add member (a search over the accounts that exist).
// Each change is one call to a member route.
export default function TeamMembers({ view }: { view: TeamPageView }) {
  const save = useMemberWrite(view);
  const [adding, setAdding] = useState(false);
  // The search lists accounts that have an email: add through the email route.
  const addViewer = (email: string) => save.mutate({ kind: "add", email, role: "viewer" });
  return (
    <Card role="region" aria-label="Team members" className="gap-0 py-0">
      <CardHeader className="border-b py-4">
        <CardTitle>Members</CardTitle>
      </CardHeader>
      {view.members.length === 0 && <div className="text-muted-foreground px-4 py-3 text-sm">This team has no member yet.</div>}
      {view.members.map((m) => (
        <div className={row} key={m.accountId}>
          <div className="min-w-0 grow">
            <span className="font-medium">{m.username}</span>
            {view.canManageMembers && m.email !== "" && <span className="text-muted-foreground text-xs"> {m.email}</span>}
          </div>
          {view.canManageMembers ? (
            <>
              <NativeSelect
                className="w-32"
                aria-label={`Role of ${m.username}`}
                value={m.role}
                disabled={save.isPending}
                onChange={(e) => save.mutate({ kind: "role", accountId: m.accountId, role: e.target.value as MemberRole })}
              >
                {memberRoles.map((r) => (
                  <option key={r} value={r}>
                    {r}
                  </option>
                ))}
              </NativeSelect>
              <Button
                type="button"
                variant="destructive-outline"
                size="sm"
                aria-label={`Remove ${m.username}`}
                disabled={save.isPending}
                onClick={() => {
                  // It saves at once: ask first.
                  if (window.confirm(`Remove ${m.username} from this team? They lose the access it gives them now.`)) {
                    save.mutate({ kind: "remove", accountId: m.accountId });
                  }
                }}
              >
                Remove
              </Button>
            </>
          ) : (
            <Badge variant="outline">{m.role}</Badge>
          )}
        </div>
      ))}
      {save.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={save.error} />
        </div>
      )}
      {view.canEdit && (
        <>
          <CardFooter className="bg-muted/40 justify-end gap-2 border-t py-3">
            <Button type="button" variant="outline" size="sm" onClick={() => setAdding(!adding)}>
              Add member
            </Button>
          </CardFooter>
          {adding && <Search view={view} onAdd={addViewer} busy={save.isPending} />}
        </>
      )}
      {view.canManageMembers && <AddByEmail write={save} teamId={view.team.id} />}
    </Card>
  );
}

// Search filters the SSO accounts in the browser, by username or email. It
// lists nothing until something is typed, and at most 10 accounts. Only an
// admin gets here, so /api/users is read for an admin only.
function Search({ view, onAdd, busy }: { view: TeamPageView; onAdd: (email: string) => void; busy: boolean }) {
  const [text, setText] = useState("");
  const users = useQuery({ queryKey: ["users"], queryFn: () => api.get<UserView[]>("/api/users"), enabled: view.canEdit });
  const q = text.trim().toLowerCase();
  const onTeam = new Set(view.members.map((m) => m.accountId));
  const found =
    q === ""
      ? []
      : (users.data ?? [])
          .filter((u) => u.kind === "sso" && !onTeam.has(u.id) && (u.username.toLowerCase().includes(q) || u.email.toLowerCase().includes(q)))
          .slice(0, MAX_RESULTS);
  return (
    <section className="border-t" aria-label="Add member">
      <div className="px-4 py-3">
        <Input type="search" aria-label="Search" placeholder="Search by name or email" maxLength={100} value={text} onChange={(e) => setText(e.target.value)} />
      </div>
      {users.isPending && <Loading />}
      {users.isError && (
        <div className="px-4 pb-3">
          <ErrorBox error={users.error} />
        </div>
      )}
      {users.data && q !== "" && found.length === 0 && <div className={cn(row, "text-muted-foreground")}>Nobody to add.</div>}
      {found.map((u) => (
        <div className={row} key={u.id}>
          <div className="min-w-0 grow">
            <span className="font-medium">{u.username}</span> <span className="text-muted-foreground text-xs">{u.email}</span>
          </div>
          <Button type="button" variant="outline" size="sm" aria-label={`Add ${u.username}`} disabled={busy} onClick={() => onAdd(u.email)}>
            Add
          </Button>
        </div>
      ))}
    </section>
  );
}

// AddByEmail adds a person by email, with a role, through the member route.
// The server makes the account (as invited) when it is new. A refusal, such
// as an email the allowlist does not accept, is shown and the box keeps the
// email.
function AddByEmail({ write, teamId }: { write: ReturnType<typeof useMemberWrite>; teamId: number }) {
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<MemberRole>("viewer");
  const submit = () => {
    const typed = email.trim();
    if (typed === "" || write.isPending) return;
    write.mutate({ kind: "add", email: typed, role }, { onSuccess: () => setEmail("") });
  };
  return (
    <div className="add-email grid gap-2 border-t px-4 py-4">
      <Label htmlFor={`team-${teamId}-email`}>Add by email</Label>
      <div className="flex items-center gap-2">
        <Input
          id={`team-${teamId}-email`}
          type="text"
          inputMode="email"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          maxLength={254}
          value={email}
          onChange={(e) => {
            setEmail(e.target.value);
            write.reset();
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              submit();
            }
          }}
        />
        <NativeSelect className="w-32" aria-label="Role of the new member" value={role} onChange={(e) => setRole(e.target.value as MemberRole)}>
          {memberRoles.map((r) => (
            <option key={r} value={r}>
              {r}
            </option>
          ))}
        </NativeSelect>
        <Button type="button" variant="outline" size="sm" disabled={write.isPending} onClick={submit}>
          Add email
        </Button>
      </div>
      <div className="text-muted-foreground text-xs">
        A new email makes the account now, as invited, and puts it on this team with the role you pick.
      </div>
    </div>
  );
}
