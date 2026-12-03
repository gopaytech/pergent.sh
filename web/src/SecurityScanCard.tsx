import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";

import { Button } from "@/components/ui/button";

import { api, type ChainEntryView, type ChainRef, type ChainView } from "./api";
import ChainEditor from "./ChainEditor";
import { FoldCard } from "./Fold";
import { useWrite } from "./layout/write";
import { chainSource, modelHelp, modelNames } from "./modelSummary";
import { useClearMark } from "./ReviewersCard";
import SourceBadge from "./SourceBadge";
import { ErrorBox, Loading } from "./ui";

const title = "Security scan";
const help = `${modelHelp} A scan uses only the first usable one.`;

// ownSource is the source a list has when it is the list of its own level:
// the repository's, the team's, or the global one.
const ownSource = { repo: "repository", team: "team", global: "global" } as const;

// SecurityScanCard is the one Security scan card of a settings page: the
// global, a team's or a repository's. It holds the models a security scan
// uses at that level, and folds to their names in order (after
// summaryPrefix, such as the global switch's On or Off). before is drawn
// above the models (the global switch), after below them (the repository's
// limits). The server says who edits the models (readOnly). Without
// resetPath, the models are cleared by saving none (global and team); with
// it, by POST resetPath (repository).
export default function SecurityScanCard({
  path,
  resetPath,
  queryKey,
  invalidate,
  paused,
  before,
  after,
  summaryPrefix,
}: {
  path: string;
  resetPath?: string;
  queryKey: unknown[];
  // invalidate lists the query keys to read again after a change: every
  // page that shows scan models. queryKey itself is never read again.
  invalidate: unknown[][];
  // paused is a paused repository: nothing there is edited.
  paused?: boolean;
  before?: ReactNode;
  after?: ReactNode;
  summaryPrefix?: string;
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
            label="Security scan models"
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
  const names = modelNames(c);
  const summary = summaryPrefix ? [summaryPrefix, names].filter((p) => p !== "").join(" · ") : names;
  return (
    <FoldCard label={title} title={title} summary={summary}>
      {before}
      <div className="text-muted-foreground border-b px-4 py-3 text-sm">{help}</div>
      {body}
      {after}
    </FoldCard>
  );
}
