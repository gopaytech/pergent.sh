import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

import { api, paths, type LibrarySkill } from "../api";
import { useWrite } from "../layout/write";
import { refreshTeamSkillUsers, skillsKey, useSkillScope } from "../skillScope";
import { ErrorBox } from "../ui";
import { SkillList } from "./Skills";

// TeamSkills is the Skills tab of a team page: the team's own skills, read by
// every member. Maintainers and admins add them: write one (New skill), copy
// one from the global library, or install from git. A repository the team owns
// names one as team:<name> in its skill list.
export default function TeamSkills({ team }: { team: number }) {
  const { canWrite } = useSkillScope();
  const [copying, setCopying] = useState(false);
  return (
    <>
      <p className="text-muted-foreground text-sm">
        The team's skills. Every member of the team reads them. A repository this team owns names one as team:name in its skill
        list.
      </p>
      {canWrite && (
        <div className="flex flex-wrap items-center gap-2">
          <Button asChild size="sm">
            <Link to={paths.teamSkillNew(team)}>New skill</Link>
          </Button>
          <Button type="button" variant="outline" size="sm" onClick={() => setCopying(!copying)}>
            Copy from library
          </Button>
          <Button asChild variant="outline" size="sm">
            <Link to={paths.teamSkillInstall(team)}>Install from git</Link>
          </Button>
        </div>
      )}
      {canWrite && copying && <CopyFromLibrary team={team} onDone={() => setCopying(false)} />}
      <SkillList />
    </>
  );
}

// CopyFromLibrary copies one global library skill into the team under a name
// the team chooses; the copy is the team's own, written in the dashboard.
function CopyFromLibrary({ team, onDone }: { team: number; onDone: () => void }) {
  const client = useQueryClient();
  const write = useWrite();
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  const [picked, setPicked] = useState("");
  const [newName, setNewName] = useState<string>();
  const from = picked || library.data?.[0]?.name || "";
  const name = newName ?? from;
  const copy = useMutation({
    mutationFn: () => write("POST", paths.apiTeamSkillFromLibrary(team, from), { name: name.trim() }),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: skillsKey({ team }) });
      void refreshTeamSkillUsers(client, { team });
      onDone();
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    copy.mutate();
  };
  return (
    <Card>
      <form className="flex flex-wrap items-end gap-3 px-4" aria-label="Copy from library" onSubmit={submit}>
        <div className="grid min-w-0 grow gap-2">
          <Label htmlFor="lib-skill">Library skill</Label>
          <select
            id="lib-skill"
            className="border-input bg-background h-9 rounded-md border px-2 text-sm"
            value={from}
            onChange={(e) => {
              setPicked(e.target.value);
              setNewName(undefined);
            }}
          >
            {library.data?.map((s) => (
              <option key={s.name} value={s.name}>
                {s.name}
              </option>
            ))}
          </select>
        </div>
        <div className="grid min-w-0 grow gap-2">
          <Label htmlFor="lib-skill-name">Name in the team</Label>
          <Input
            id="lib-skill-name"
            type="text"
            autoComplete="off"
            maxLength={100}
            pattern="[A-Za-z0-9][A-Za-z0-9._\-]*"
            title="Letters, digits, dots, dashes and underscores, starting with a letter or digit"
            value={name}
            onChange={(e) => setNewName(e.target.value)}
            required
          />
        </div>
        <Button type="submit" disabled={copy.isPending || from === ""}>
          Copy skill
        </Button>
      </form>
      {library.isError && (
        <div className="px-4 pt-3">
          <ErrorBox error={library.error} />
        </div>
      )}
      {copy.isError && (
        <div className="px-4 pt-3">
          <ErrorBox error={copy.error} />
        </div>
      )}
    </Card>
  );
}
