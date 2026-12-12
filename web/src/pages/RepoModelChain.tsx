import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";

import { paths, type ChainEntryView, type ChainRef, type ChainView } from "../api";
import ChainEditor from "../ChainEditor";
import { chainSource } from "../modelSummary";
import SourceBadge, { hasBadge } from "../SourceBadge";
import { useWrite } from "../layout/write";
import ReviewersCard, { repoChainQuery, useClearMark } from "../ReviewersCard";
import { ErrorBox, Loading } from "../ui";

// RepoModelChain is a repository's Review models card. Reviewer 1 is its
// models: the ones its reviews try in order. It uses its owner team's
// models, else the global review models, until it is given its own.
// Reviewers 2 to 5 and the judge are the card's (ReviewersCard). Everyone
// who sees the repository sees it; an admin and a maintainer of its owner
// team change it (the server says which: readOnly). ownerTeam says whether
// the repository has an owner team, for the words of Clear.
export default function RepoModelChain({
  instance,
  project,
  ownerTeam,
  defaultOpen,
}: {
  instance: string;
  project: string;
  ownerTeam: boolean;
  defaultOpen?: boolean;
}) {
  return (
    <ReviewersCard
      instance={instance}
      project={project}
      defaultOpen={defaultOpen}
      first={<ReviewerOne instance={instance} project={project} ownerTeam={ownerTeam} />}
    />
  );
}

// clearText is the question Clear asks: it resets reviewer 1 only.
const clearText = (ownerTeam: boolean) =>
  `Reviewer 1 then uses ${ownerTeam ? "the team's models" : "the global review models"}. Reviewers 2 to 5 and the judge stay.`;

// ReviewerOne is reviewer 1: the models in effect, with Edit and, while the
// repository has its own, Clear. Editing inherited models gives the
// repository its own, starting from them; Clear drops them (POST
// .../chain/reset), and leaves reviewers 2 to 5 and the judge as they are.
function ReviewerOne({ instance, project, ownerTeam }: { instance: string; project: string; ownerTeam: boolean }) {
  const client = useQueryClient();
  const write = useWrite();
  const query = repoChainQuery(instance, project);
  const chain = useQuery(query);
  const [editing, setEditing] = useState(false);
  const [note, setNote] = useState("");
  const done = (next: ChainView, message: string) => {
    client.setQueryData(query.queryKey, next);
    // The repository page names position 1 of the chain in effect, and the
    // reviewers' warnings compare their first models with it.
    client.invalidateQueries({ queryKey: ["repo", instance] });
    client.invalidateQueries({ queryKey: ["repo-reviewers", instance, project] });
    client.invalidateQueries({ queryKey: ["security-chain"] });
    client.invalidateQueries({ queryKey: ["team-security-chain"] });
    client.invalidateQueries({ queryKey: ["admin-security-chain"] });
    setEditing(false);
    setNote(message);
  };
  const save = useMutation({
    mutationFn: (entries: ChainRef[]) => write<ChainView>("PUT", paths.apiRepoChain(instance, project), { entries }),
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Saved."),
  });
  const reset = useMutation({
    mutationFn: () => write<ChainView>("POST", paths.apiRepoChainReset(instance, project), {}),
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Cleared."),
  });
  const clear = useClearMark();
  const busy = save.isPending || reset.isPending;
  const can = chain.isSuccess && !chain.data.readOnly;
  const own = chain.isSuccess && chain.data.source === "repository";
  return (
    <div role="group" aria-label="Reviewer 1" className="border-b">
      <div className="flex items-center gap-2 px-4 py-3 text-sm">
        <b className="min-w-0 grow font-semibold">Reviewer 1</b>
        {can && !editing && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-label="Edit reviewer 1"
            disabled={busy}
            onClick={() => {
              setNote("");
              setEditing(true);
            }}
          >
            Edit
          </Button>
        )}
        {can && own && !editing && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={busy}
            onClick={() => {
              if (window.confirm(clearText(ownerTeam))) reset.mutate();
            }}
          >
            Clear
          </Button>
        )}
      </div>
      {chain.isPending && <Loading />}
      {chain.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={chain.error} />
        </div>
      )}
      {chain.isSuccess && (
        <ChainBody
          chain={chain.data}
          editing={editing}
          busy={busy}
          onSave={(entries) => save.mutate(entries)}
          onCancel={() => setEditing(false)}
          onClear={(e) => clear.mutate(e)}
        />
      )}
      {note && (
        <div className="text-ok border-t px-4 py-3 text-sm" role="status">
          {note}
        </div>
      )}
      {save.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={save.error} />
        </div>
      )}
      {reset.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={reset.error} />
        </div>
      )}
      {clear.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={clear.error} />
        </div>
      )}
    </div>
  );
}

function ChainBody({
  chain,
  editing: asked,
  busy,
  onSave,
  onCancel,
  onClear,
}: {
  chain: ChainView;
  editing: boolean;
  busy: boolean;
  onSave: (entries: ChainRef[]) => void;
  onCancel: () => void;
  onClear: (e: ChainEntryView) => void;
}) {
  const own = chain.source === "repository";
  // The editor starts from the chain in effect, and the server's choices say
  // what it may hold.
  const editing = !chain.readOnly && asked;
  return (
    <>
      {hasBadge(chainSource(chain)) && (
        <div className="text-muted-foreground px-4 pb-3 text-sm">
          <SourceBadge source={chainSource(chain)} />
        </div>
      )}
      {own && chain.savedByAdmin && <div className="text-muted-foreground px-4 pb-3 text-sm">An admin saved these models.</div>}
      <ChainEditor
        // A new answer from the server, or the start of an edit, starts the editor again.
        key={`${JSON.stringify(chain)}:${editing}`}
        label="Reviewer 1 models"
        value={chain}
        choices={editing ? chain.choices : []}
        readOnly={!editing}
        busy={busy}
        onSave={onSave}
        onClear={onClear}
      />
      {editing && (
        <div className="flex gap-2 border-t px-4 py-3">
          <Button type="button" variant="outline" size="sm" disabled={busy} onClick={onCancel}>
            Cancel
          </Button>
        </div>
      )}
    </>
  );
}
