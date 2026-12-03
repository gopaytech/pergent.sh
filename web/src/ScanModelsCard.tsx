import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";

import { api, type ChainEntryView, type ChainRef, type ChainView } from "./api";
import ChainEditor from "./ChainEditor";
import { FoldCard } from "./Fold";
import { useWrite } from "./layout/write";
import { chainSource, modelHelp, modelNames } from "./modelSummary";
import { useClearMark } from "./ReviewersCard";
import SourceBadge from "./SourceBadge";
import { ErrorBox, Loading } from "./ui";

const title = "Security scan models";
const help = `${modelHelp} A scan uses only the first usable one.`;

// ownSource is the source a list has when it is the list of its own level:
// the repository's, the team's, or the admin's.
const ownSource = { repo: "repository", team: "team", global: "global" } as const;

// ScanModelsCard is the list of models a security scan uses at one level:
// the admin's, a team's or a repository's. It folds to the model names in
// order and shows where the list in effect comes from. The server says who
// edits (readOnly). Without resetPath, the list is cleared by saving it with
// no entries (admin and team); with it, by POST resetPath (repository).
// plain draws a Card, as the team's Models tab does; the default folds.
export default function ScanModelsCard({
  path,
  resetPath,
  queryKey,
  invalidate,
  plain,
  paused,
}: {
  path: string;
  resetPath?: string;
  queryKey: unknown[];
  // invalidate lists the query keys to read again after a change: every
  // page that shows a scan list. queryKey itself is never read again.
  invalidate: unknown[][];
  plain?: boolean;
  // paused is a paused repository: nothing there is edited.
  paused?: boolean;
}) {
  const client = useQueryClient();
  const write = useWrite();
  const chain = useQuery({ queryKey, queryFn: () => api.get<ChainView>(path) });
  const [editing, setEditing] = useState(false);
  const [note, setNote] = useState("");
  const done = (next: ChainView, message: string) => {
    client.setQueryData(queryKey, next);
    // The answer is this list's new state, so it is not read again.
    const self = JSON.stringify(queryKey);
    for (const k of invalidate) void client.invalidateQueries({ queryKey: k, predicate: (q) => JSON.stringify(q.queryKey) !== self });
    setEditing(false);
    setNote(message);
  };
  const save = useMutation({
    mutationFn: (entries: ChainRef[]) => write<ChainView>("PUT", path, { entries }),
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Saved."),
  });
  const clearList = useMutation({
    mutationFn: () => (resetPath ? write<ChainView>("POST", resetPath, {}) : write<ChainView>("PUT", path, { entries: [] })),
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Cleared."),
  });
  const clear = useClearMark();
  const busy = save.isPending || clearList.isPending;
  const c = chain.data;
  const can = c !== undefined && !c.readOnly && !paused;
  const own = c !== undefined && c.source === ownSource[c.scope] && c.entries.length > 0;
  const shown = can && editing;
  // No scan list holds a fixed entry: the config file's models are free here,
  // in any place, so the editor must not pin them in front or drop them.
  const free = (list: ChainEntryView[]) => list.map((e) => ({ ...e, fixed: false }));
  const view = c && { ...c, entries: free(c.entries), choices: free(c.choices) };
  const body = (
    <>
      {note && (
        <div className="text-ok border-b px-4 py-3 text-sm" role="status">
          {note}
        </div>
      )}
      {chain.isPending && <Loading />}
      {chain.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={chain.error} onRetry={() => void chain.refetch()} />
        </div>
      )}
      {c && (
        <>
          <div className="text-muted-foreground flex flex-wrap items-center gap-2 px-4 py-3 text-sm">
            <span className="min-w-0 grow">
              <SourceBadge source={chainSource(c)} />
            </span>
            {can && !editing && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                aria-label="Edit scan models"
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
                aria-label="Clear scan models"
                disabled={busy}
                onClick={() => {
                  if (window.confirm("Clear these scan models? Scans then use the next level, or the review models.")) clearList.mutate();
                }}
              >
                Clear
              </Button>
            )}
          </div>
          <ChainEditor
            // A new answer from the server, or the start of an edit, starts the editor again.
            key={`${JSON.stringify(c)}:${shown}`}
            label="Scan models"
            value={view ?? c}
            choices={shown && view ? view.choices : []}
            readOnly={!shown}
            allowEmpty={!resetPath}
            busy={busy}
            onSave={(entries) => save.mutate(entries)}
            onCancel={() => setEditing(false)}
            onClear={(e) => clear.mutate(e, { onSuccess: () => void client.invalidateQueries({ queryKey }) })}
          />
        </>
      )}
      {save.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={save.error} />
        </div>
      )}
      {clearList.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={clearList.error} />
        </div>
      )}
      {clear.isError && (
        <div className="px-4 py-3">
          <ErrorBox error={clear.error} />
        </div>
      )}
    </>
  );
  if (plain) {
    return (
      <Card role="region" aria-label={title} className="gap-0 py-0">
        <CardHeader className="border-b py-4">
          <CardTitle>{title}</CardTitle>
          <CardDescription>{help}</CardDescription>
        </CardHeader>
        {body}
      </Card>
    );
  }
  return (
    <FoldCard label={title} title={title} summary={modelNames(c)}>
      <div className="text-muted-foreground border-b px-4 py-3 text-sm">{help}</div>
      {body}
    </FoldCard>
  );
}
