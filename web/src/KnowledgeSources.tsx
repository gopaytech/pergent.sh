// The sources of the knowledge base, on the global settings page and on a
// team's page. A source's texts, and the errors of its server, are shown as
// text only.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

import { api, paths, type KnowledgeHealthView, type KnowledgeScope, type KnowledgeSourcesView, type KnowledgeSourceView } from "./api";
import { KnowledgeForm, reconnectText } from "./KnowledgeForm";
import { useWrite } from "./layout/write";
import { ErrorBox, Loading, focusLost } from "./ui";

// knowledgeLine stands under each heading of the knowledge base.
export const knowledgeLine =
  "Before a review, a model reads the MR description and finds the docs it refers to in these sources. Doc text is not stored.";
const teamNote =
  "pergent.sh only sends MCP requests to a source and only shows MCP answers, never a raw response. An MCP server you run yourself must require a token, so another team cannot use it just by typing its address.";

const muted = "text-muted-foreground";

// healthText is how the calls to a source went in the last 7 days.
function healthText(h: KnowledgeHealthView): string {
  if (h.read === 0 && h.failed === 0) return "Last 7 days: no calls";
  const last = h.lastError === "" ? "" : ` · last error: ${h.lastError}`;
  return `Last 7 days: ${h.read} calls worked, ${h.failed} failed${last}`;
}

// KnowledgeSources lists the global sources, or a team's own and the global
// ones it may use, and adds, changes and removes the ones the session manages.
export function KnowledgeSources({ scope }: { scope: KnowledgeScope }) {
  const sources = useQuery({
    queryKey: ["knowledge", scope === "global" ? "global" : scope.team],
    queryFn: () => api.get<KnowledgeSourcesView>(paths.apiKnowledge(scope)),
  });
  return (
    <div className="grid grid-cols-1 gap-3 text-sm wrap-anywhere">
      <p className={muted}>{knowledgeLine}</p>
      {sources.isPending && <Loading />}
      {sources.isError && <ErrorBox error={sources.error} onRetry={() => void sources.refetch()} />}
      {sources.data && <Lists scope={scope} v={sources.data} />}
    </div>
  );
}

// useFormOpen is whether a form is open. When it closes and takes the focus
// with it, the button that opened it gets the focus. It closes when the right
// to edit is lost, and what was typed in it goes with it.
function useFormOpen(canEdit: boolean) {
  const [form, setForm] = useState<"shut" | "open" | "closed">("shut");
  if (!canEdit && form !== "shut") setForm("shut");
  return {
    open: canEdit && form === "open",
    focusBack: form === "closed",
    show: () => setForm("open"),
    close: (focus: boolean) => setForm(focus ? "closed" : "shut"),
  };
}

function Lists({ scope, v }: { scope: KnowledgeScope; v: KnowledgeSourcesView }) {
  const adding = useFormOpen(v.canEdit);
  const list = useRef<HTMLElement>(null);
  const addButton = useRef<HTMLButtonElement>(null);
  // The card of a removed source goes away, and the focus may go with it.
  const removed = (card: Element | null) => {
    if (focusLost(card)) (addButton.current ?? list.current)?.focus();
  };
  const team = scope !== "global";
  return (
    <>
      {team && v.canEdit && <div className="bg-muted/40 rounded-md border px-3 py-2">{teamNote}</div>}
      <section ref={list} tabIndex={-1} className="grid grid-cols-1 gap-3" aria-label={team ? "Team sources" : "Sources"}>
        {team && <h3 className="m-0 text-sm font-semibold">Team sources</h3>}
        {v.sources.length === 0 && <div className={muted}>No sources yet.</div>}
        {v.sources.map((s) => (
          <SourceCard key={s.id} scope={scope} source={s} canEdit={v.canEdit} onRemoved={removed} />
        ))}
        {v.canEdit &&
          (adding.open ? (
            <KnowledgeForm scope={scope} onClose={adding.close} />
          ) : (
            <div>
              <Button ref={addButton} type="button" size="sm" autoFocus={adding.focusBack} onClick={adding.show}>
                {team ? "Add team source" : "Add source"}
              </Button>
            </div>
          ))}
      </section>
      {team && (
        <section className="grid grid-cols-1 gap-3" aria-label="From global settings">
          <h3 className="m-0 text-sm font-semibold">From global settings</h3>
          {v.global.length === 0 && <div className={muted}>No global source for this team.</div>}
          {v.global.map((s) => (
            <SourceCard key={s.id} scope={scope} source={s} global />
          ))}
        </section>
      )}
    </>
  );
}

// SourceCard is one source. global marks an admins' source on a team's page,
// which has no buttons there.
function SourceCard({
  scope,
  source,
  canEdit = false,
  global = false,
  onRemoved,
}: {
  scope: KnowledgeScope;
  source: KnowledgeSourceView;
  canEdit?: boolean;
  global?: boolean;
  onRemoved?: (card: Element | null) => void;
}) {
  const write = useWrite();
  const client = useQueryClient();
  const editing = useFormOpen(canEdit);
  const card = useRef<HTMLDivElement>(null);
  const remove = useMutation({
    mutationFn: () => write<void>("DELETE", paths.apiKnowledgeSource(scope, source.id)),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["knowledge"] }),
        client.invalidateQueries({ queryKey: ["repo-knowledge"] }),
      ]);
      onRemoved?.(card.current);
    },
  });
  const confirmRemove = () => {
    if (window.confirm(`Remove ${source.name}? Its header value is deleted, and reviews no longer read docs from it.`)) remove.mutate();
  };
  if (editing.open) return <KnowledgeForm scope={scope} source={source} onClose={editing.close} />;
  return (
    <div ref={card} className="bg-card grid grid-cols-1 gap-1 rounded-lg border p-4" role="group" aria-label={source.name}>
      <div className="flex flex-wrap items-center gap-2">
        <b className="min-w-0 font-semibold">{source.name}</b>
        {global && <Badge variant="grey">Global</Badge>}
      </div>
      {source.description !== "" && <div>{source.description}</div>}
      {source.url !== "" && <div className={`${muted} font-mono text-xs break-all`}>{source.url}</div>}
      {source.serverName !== "" && (
        <div className={muted}>
          Server: {source.serverName}
          {source.serverVersion !== "" && ` · version ${source.serverVersion}`}
        </div>
      )}
      {/* Only who manages a global source learns which teams use it. */}
      {scope === "global" && (
        <div className={muted}>
          {source.teams.length === 0 ? "No team uses it yet." : `Teams: ${source.teams.map((t) => t.name).join(", ")}`}
        </div>
      )}
      {source.headerBroken && (
        <div className="text-warn">The stored header value can't be opened. Nothing is read until it is typed again.</div>
      )}
      {source.reconnect && <div className="text-warn">{reconnectText}</div>}
      {source.tools.length === 0 ? (
        <div className={muted}>No tool is offered.</div>
      ) : (
        <ul className="my-1 grid grid-cols-1 gap-1" aria-label={`Tools of ${source.name}`}>
          {source.tools.map((t) => (
            <li key={t.name} className="font-mono text-xs font-semibold break-all">
              {t.name}
            </li>
          ))}
        </ul>
      )}
      <div className={`${muted} text-xs`}>{healthText(source.health)}</div>
      {canEdit && (
        <div className="mt-2 flex flex-wrap gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-label={`Edit ${source.name}`}
            autoFocus={editing.focusBack}
            disabled={remove.isPending}
            onClick={editing.show}
          >
            Edit
          </Button>
          <Button
            type="button"
            variant="destructive-outline"
            size="sm"
            aria-label={`Remove ${source.name}`}
            disabled={remove.isPending}
            onClick={confirmRemove}
          >
            Remove
          </Button>
        </div>
      )}
      {remove.isError && <ErrorBox error={remove.error} />}
    </div>
  );
}
