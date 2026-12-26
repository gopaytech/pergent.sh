import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { api, paths, type ChainEntryView, type ChainRef, type ChainView, type TeamModelsView, type TeamModelView } from "../api";
import ChainEditor from "../ChainEditor";
import { FoldCard, openFoldOf } from "../Fold";
import SecurityScanCard from "../SecurityScanCard";
import SourceBadge, { hasBadge } from "../SourceBadge";
import { chainSource, modelHelp } from "../modelSummary";
import { useWrite } from "../layout/write";
import MarkBanner, { markText } from "../MarkBanner";
import { AddModelForm, EditModelForm, keyLine, windowText } from "../ModelForms";
import { ModelTestButton } from "../ModelTest";
import { ErrorBox, Loading } from "../ui";

// muted is a small grey line under a model's name.
const muted = "text-muted-foreground text-xs";
// pad is the room around a line in a card.
const pad = "px-4 py-3";

// TeamModelsTab is the Models tab of a team's page: the team's own models
// and keys, and its review models. Every member sees them (never a key, and a viewer
// no base URL); a maintainer of the team, or an admin, changes them. The
// team's entries run only for repositories the team owns.
export default function TeamModelsTab({ team }: { team: number }) {
  const models = useQuery({
    queryKey: ["team-models", team],
    queryFn: () => api.get<TeamModelsView>(paths.apiTeamModels(team)),
  });
  if (models.isPending) return <Loading />;
  if (models.isError) return <ErrorBox error={models.error} />;
  const v = models.data;
  return (
    <>
      <ModelList team={team} v={v} />
      <TeamChain team={team} />
      <SecurityScanCard
        path={paths.apiTeamSecurityChain(team)}
        queryKey={["team-security-chain", team]}
        invalidate={[["team-security-chain", team], ["team-models", team], ["security-chain"], ["admin-security-chain"], ["security"]]}
        afterClear="Scans then use the global security scan models, or the review models."
      />
    </>
  );
}

// ModelList is the team's Model list: its models, and for a maintainer the
// Add model button in the card's title, which opens the form inside the card.
function ModelList({ team, v }: { team: number; v: TeamModelsView }) {
  const [adding, setAdding] = useState(false);
  const changed = useTeamChanged(team);
  return (
    <FoldCard
      label="Model list"
      title="Model list"
      defaultOpen
      actions={
        v.canEdit &&
        !adding && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={(e) => {
              // The form opens inside the card: a folded card opens first.
              openFoldOf(e.currentTarget);
              setAdding(true);
            }}
          >
            Add model
          </Button>
        )
      }
    >
      <div className={cn(pad, "text-muted-foreground text-sm")}>
        The team's own models and keys. They run only for repositories this team owns, and only where review models or security scan models name them.
      </div>
      <MarkBanner entries={v.models} />
      {v.models.length === 0 && <div className="text-muted-foreground px-4 py-3 text-sm">No models yet.</div>}
      {v.models.map((m) => (
        <TeamModelRow key={m.id} team={team} m={m} canEdit={v.canEdit} windowOff={v.windowOff} compactionOff={v.compactionOff} />
      ))}
      {v.canEdit && adding && (
        <AddModelForm<TeamModelView>
          path={paths.apiTeamModels(team)}
          testPath={paths.apiTeamModelsTest(team)}
          windowOff={v.windowOff}
          compactionOff={v.compactionOff}
          onCancel={() => setAdding(false)}
          onAdded={changed}
        />
      )}
    </FoldCard>
  );
}

// useTeamChanged reads again what a change of a team's entries moves: its
// list, its chain and the repository chains.
function useTeamChanged(team: number) {
  const client = useQueryClient();
  return () => {
    client.invalidateQueries({ queryKey: ["team-models", team] });
    client.invalidateQueries({ queryKey: ["team-limits", team] });
    client.invalidateQueries({ queryKey: ["team-chain", team] });
    client.invalidateQueries({ queryKey: ["repo-chain"] });
    client.invalidateQueries({ queryKey: ["repo-reviewers"] });
    client.invalidateQueries({ queryKey: ["security-chain"] });
    client.invalidateQueries({ queryKey: ["team-security-chain"] });
    client.invalidateQueries({ queryKey: ["admin-security-chain"] });
  };
}

function TeamModelRow({
  team,
  m,
  canEdit,
  windowOff,
  compactionOff,
}: {
  team: number;
  m: TeamModelView;
  canEdit: boolean;
  windowOff: string;
  compactionOff: string;
}) {
  const write = useWrite();
  const changed = useTeamChanged(team);
  const [editing, setEditing] = useState(false);
  const remove = useMutation({ mutationFn: () => write<void>("DELETE", paths.apiTeamModel(team, m.id)), onSuccess: changed });
  const clear = useMutation({ mutationFn: () => write<void>("DELETE", paths.apiTeamModelMark(team, m.id)), onSuccess: changed });
  const confirmRemove = () => {
    const chains = m.usedIn.length > 0 ? `, and it is removed from: ${m.usedIn.join(", ")}` : "";
    if (window.confirm(`Remove ${m.name}? Its key is deleted${chains}.`)) remove.mutate();
  };
  return (
    <div className="flex flex-col gap-1 border-b px-4 py-3 text-sm last:border-b-0" role="group" aria-label={m.name}>
      <b className="font-semibold">{m.name}</b>
      <div className="text-muted-foreground font-mono text-xs">
        {m.provider} / {m.model}
      </div>
      {windowText(m.contextWindow, m.maxOutput) !== "" && (
        <div className={muted} title="Context window / Max output">
          {windowText(m.contextWindow, m.maxOutput)}
        </div>
      )}
      {m.baseURL && <div className={muted}>Base URL {m.baseURL}</div>}
      <div className={muted}>{keyLine(m)}</div>
      {m.usedIn.length > 0 && <div className={muted}>Used in: {m.usedIn.join(", ")}</div>}
      {m.mark?.live && (
        <div className="flex items-center gap-3">
          <span className="text-warn min-w-0 grow text-xs">Marked: {markText(m.mark)}</span>
          {canEdit && (
            <Button type="button" variant="outline" size="sm" aria-label={`Clear mark of ${m.name}`} disabled={clear.isPending} onClick={() => clear.mutate()}>
              Clear mark
            </Button>
          )}
        </div>
      )}
      {canEdit && !editing && (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <ModelTestButton path={paths.apiTeamModelTest(team, m.id)} label={`Test ${m.name}`} />
          <Button type="button" variant="outline" size="sm" aria-label={`Edit ${m.name}`} disabled={remove.isPending} onClick={() => setEditing(true)}>
            Edit
          </Button>
          <Button type="button" variant="destructive-outline" size="sm" aria-label={`Remove ${m.name}`} disabled={remove.isPending} onClick={confirmRemove}>
            Remove
          </Button>
        </div>
      )}
      {editing && (
        <EditModelForm
          m={m}
          path={paths.apiTeamModel(team, m.id)}
          testPath={paths.apiTeamModelsTest(team)}
          windowOff={windowOff}
          compactionOff={compactionOff}
          onDone={() => setEditing(false)}
          onSaved={changed}
        />
      )}
      {remove.isError && <ErrorBox error={remove.error} />}
      {clear.isError && <ErrorBox error={clear.error} />}
    </div>
  );
}

// clearTeamText is the question the team's Clear asks.
const clearTeamText = "Clear the team's models? Its repositories then use the global review models, unless a repository has its own.";

// TeamChain is the team's Review models: the models the team's repositories
// use, unless a repository has its own. While the team has none, the server
// shows the global review models they use instead; Set team models then
// starts from none. Clear goes back to the global review models: it saves
// no models (PUT with no entries), which the server takes as none of its own.
function TeamChain({ team }: { team: number }) {
  const client = useQueryClient();
  const write = useWrite();
  const key = ["team-chain", team];
  const chain = useQuery({ queryKey: key, queryFn: () => api.get<ChainView>(paths.apiTeamChain(team)) });
  const [starting, setStarting] = useState(false);
  const [note, setNote] = useState("");
  const put = (entries: ChainRef[]) => write<ChainView>("PUT", paths.apiTeamChain(team), { entries });
  const done = (next: ChainView, message: string) => {
    client.setQueryData(key, next);
    client.invalidateQueries({ queryKey: ["team-models", team] });
    client.invalidateQueries({ queryKey: ["repo-chain"] });
    client.invalidateQueries({ queryKey: ["repo-reviewers"] });
    client.invalidateQueries({ queryKey: ["security-chain"] });
    client.invalidateQueries({ queryKey: ["team-security-chain"] });
    client.invalidateQueries({ queryKey: ["admin-security-chain"] });
    setStarting(false);
    setNote(message);
  };
  const save = useMutation({
    mutationFn: put,
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Saved."),
  });
  const clearList = useMutation({
    mutationFn: () => put([]),
    onMutate: () => setNote(""),
    onSuccess: (next) => done(next, "Cleared."),
  });
  const busy = save.isPending || clearList.isPending;
  // A team entry's mark is the team's to clear; a global entry's, an admin's.
  const clear = useMutation({
    mutationFn: (e: ChainEntryView) =>
      write<void>("DELETE", e.source === "team" ? paths.apiTeamModelMark(team, e.id) : paths.apiAdminModelMark(e.id)),
    onSuccess: () => {
      client.invalidateQueries({ queryKey: key });
      client.invalidateQueries({ queryKey: ["team-models", team] });
    },
  });
  const own = chain.data?.source === "team";
  return (
    <FoldCard label="Review models" title="Review models">
      <div className={cn(pad, "text-muted-foreground text-sm")}>
        {modelHelp} They are used for the repositories this team owns, unless a repository has its own.
      </div>
      {chain.isSuccess && hasBadge(chainSource(chain.data)) && (
        <div className={cn(pad, "pt-0")}>
          <SourceBadge source={chainSource(chain.data)} />
        </div>
      )}
      {chain.isPending && <Loading />}
      {chain.isError && (
        <div className={pad}>
          <ErrorBox error={chain.error} />
        </div>
      )}
      {chain.isSuccess && !own && (
        <>
          <div className={cn(pad, "text-muted-foreground text-sm")}>This team has no models of its own: its repositories use the global review models.</div>
          {!starting && (
            <>
              <ChainEditor
                key={JSON.stringify(chain.data)}
                label="Review models"
                value={chain.data}
                choices={[]}
                readOnly
                onSave={() => {}}
                onClear={(e) => clear.mutate(e)}
              />
              {!chain.data.readOnly && (
                <div className={pad}>
                  <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => setStarting(true)}>
                    Set team models
                  </Button>
                </div>
              )}
            </>
          )}
          {starting && (
            <ChainEditor
              label="Review models"
              value={{ ...chain.data, entries: [] }}
              choices={chain.data.choices}
              readOnly={false}
              busy={busy}
              onCancel={() => setStarting(false)}
              onSave={(entries) => save.mutate(entries)}
              onClear={(e) => clear.mutate(e)}
            />
          )}
        </>
      )}
      {chain.isSuccess && own && (
        <>
          {!chain.data.readOnly && (
            <div className={pad}>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={busy}
                onClick={() => {
                  if (window.confirm(clearTeamText)) clearList.mutate();
                }}
              >
                Clear
              </Button>
            </div>
          )}
          <ChainEditor
            // A new answer from the server starts the editor again from it.
            key={JSON.stringify(chain.data)}
            label="Review models"
            value={chain.data}
            choices={chain.data.choices}
            readOnly={chain.data.readOnly}
            allowEmpty
            busy={busy}
            onSave={(entries) => save.mutate(entries)}
            onClear={(e) => clear.mutate(e)}
          />
        </>
      )}
      {note && (
        <div className={cn(pad, "text-ok text-sm")} role="status">
          {note}
        </div>
      )}
      {save.isError && (
        <div className={pad}>
          <ErrorBox error={save.error} />
        </div>
      )}
      {clearList.isError && (
        <div className={pad}>
          <ErrorBox error={clearList.error} />
        </div>
      )}
      {clear.isError && (
        <div className={pad}>
          <ErrorBox error={clear.error} />
        </div>
      )}
    </FoldCard>
  );
}
