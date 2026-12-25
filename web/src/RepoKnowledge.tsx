// The knowledge base of one repository, on its settings page: the sources of
// its owner team with a switch for each source and tool, and a Test. A
// switch saves at once. The texts of a source are shown as text only.
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type ReactNode } from "react";

import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";

import { api, paths, type RepoKnowledgeInput, type RepoKnowledgeSourceView, type RepoKnowledgeView } from "./api";
import { reconnectText } from "./KnowledgeForm";
import { knowledgeLine } from "./KnowledgeSources";
import { KnowledgeTest } from "./KnowledgeTest";
import { useWrite } from "./layout/write";
import { ErrorBox, Loading, focusLost } from "./ui";

const muted = "text-muted-foreground";

// Which names one switch; tool "" is the source's own.
type Which = Pick<RepoKnowledgeInput, "source" | "tool">;

const same = (a: Which, b: Which) => a.source === b.source && a.tool === b.tool;

// isShown says whether the view has the switch.
const isShown = (v: RepoKnowledgeView, { source, tool }: Which) =>
  v.sources.some((s) => s.id === source && (tool === "" || s.tools.some((t) => t.name === tool)));

export function RepoKnowledge({ instance, project }: { instance: string; project: string }) {
  const write = useWrite();
  const client = useQueryClient();
  const queryKey = ["repo-knowledge", instance, project];
  const knowledge = useQuery({ queryKey, queryFn: () => api.get<RepoKnowledgeView>(paths.apiRepoKnowledge(instance, project)) });
  // A save goes on when the section goes away, so the lock is not this
  // component's own: it counts the saves of the repository.
  const mutationKey = ["repo-knowledge-save", instance, project];
  const saving = useIsMutating({ mutationKey }) > 0;
  const save = useMutation({
    mutationKey,
    mutationFn: (body: RepoKnowledgeInput) => write<RepoKnowledgeView>("PUT", paths.apiRepoKnowledge(instance, project), body),
    onSuccess: async (view) => {
      // A read that is not answered yet can hold the state before the save.
      await client.cancelQueries({ queryKey });
      client.setQueryData(queryKey, view);
    },
    // A source or a tool can be gone: the list is read again, and the switches
    // wait for it.
    onError: () => client.invalidateQueries({ queryKey }),
  });

  // The switches are disabled while a save runs, and a browser then takes the
  // focus from the one that was pressed. It gets the focus back, unless the
  // person has gone somewhere else.
  const box = useRef<HTMLDivElement>(null);
  const pressed = useRef<HTMLInputElement | null>(null);
  useEffect(() => {
    const el = pressed.current;
    if (save.isPending || saving || el === null) return;
    pressed.current = null;
    // A switch that is gone or still disabled takes no focus: the section does.
    // The person may have scrolled away: the focus must not pull the page back.
    if (focusLost(el)) (el.isConnected && !el.disabled ? el : box.current)?.focus({ preventScroll: true });
  }, [save.isPending, save.submittedAt, saving]);

  const v = knowledge.data;

  // A Test can be made while there is a source, no note and the right to it.
  // The list is read again in the background, and what comes back must not take
  // away the box with the typed text and a running Test: once it was there, it
  // stays for this repository, with its button disabled. stamp is the sources
  // that a Test last read.
  const testPath = paths.apiRepoKnowledgeTest(instance, project);
  const [tested, setTested] = useState({ path: "", stamp: "" });
  const testable = !!v && v.canEdit && v.sources.length > 0;
  const stamp = testable ? JSON.stringify(v.sources) : tested.path === testPath ? tested.stamp : "";
  if (stamp !== "" && (tested.path !== testPath || tested.stamp !== stamp)) setTested({ path: testPath, stamp });

  const press = (which: Which, on: boolean, el: HTMLInputElement) => {
    // 2 clicks can come before the switches are disabled.
    if (client.isMutating({ mutationKey }) > 0) return;
    pressed.current = el;
    save.mutate({ ...which, on });
  };
  // The error of a refused save shows at the switch that was pressed, and
  // above the list when that switch is gone.
  const refused = save.isError ? save.variables : undefined;
  const refusedShown = !!refused && !!v && isShown(v, refused);
  const oneSwitch = (which: Which, label: string, on: boolean, locked: boolean) => (
    <Switch
      aria-label={label}
      // While its save runs, a switch shows what was asked.
      checked={save.isPending && same(which, save.variables) ? save.variables.on : on}
      disabled={locked || !v?.canEdit || saving}
      onChange={(e) => press(which, e.target.checked, e.target)}
    />
  );
  const under = (which: Which) => (
    <>
      {save.isPending && same(which, save.variables) && (
        <div className={`${muted} text-xs`} role="status">
          Saving…
        </div>
      )}
      {refused && same(which, refused) && <ErrorBox error={save.error} />}
    </>
  );

  return (
    <div ref={box} tabIndex={-1} className="grid grid-cols-1 gap-3 px-4 py-3 text-sm wrap-anywhere">
      <p className={muted}>{knowledgeLine}</p>
      {knowledge.isPending && <Loading />}
      {knowledge.isError && <ErrorBox error={knowledge.error} onRetry={() => void knowledge.refetch()} />}
      {v && (
        <>
          {v.team && (
            <div>
              {v.sources.length > 0
                ? `These sources come from the owner team, ${v.team.name}.`
                : `The owner team, ${v.team.name}, has no source, so a review reads no doc.`}
            </div>
          )}
          {!v.canEdit && v.team && v.sources.length > 0 && (
            <div>Only admins and maintainers of team {v.team.name} can change these switches.</div>
          )}
          {v.imageNote !== "" && <div className="text-warn rounded-md border px-3 py-2">{v.imageNote}</div>}
          {v.note !== "" && <div className="bg-muted/40 rounded-md border px-3 py-2">{v.note}</div>}
          {refused && !refusedShown && <ErrorBox error={save.error} />}
          {v.sources.map((s) => (
            <Source key={s.id} source={s} oneSwitch={oneSwitch} under={under} />
          ))}
          {stamp !== "" && (
            // A switch changes what a Test reads: an old result goes. The text
            // above says why no Test can be made.
            <KnowledgeTest key={testPath} path={testPath} stamp={stamp} off={!testable || v.note !== ""} />
          )}
        </>
      )}
    </div>
  );
}

// Source is one source of the repository with its tools. A source that is off
// reads nothing, so the switches of its tools are disabled.
function Source({
  source,
  oneSwitch,
  under,
}: {
  source: RepoKnowledgeSourceView;
  oneSwitch: (which: Which, label: string, on: boolean, locked: boolean) => ReactNode;
  under: (which: Which) => ReactNode;
}) {
  const own = { source: source.id, tool: "" };
  // A global source can have the name of a team's own.
  const named = source.global ? `${source.name} (global)` : source.name;
  return (
    <div className="rounded-lg border" role="group" aria-label={named}>
      <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2.5 gap-y-1 p-3">
        <div className="flex h-5 items-center">{oneSwitch(own, named, source.on, false)}</div>
        <div className="flex flex-wrap items-center gap-2">
          <b className="min-w-0 font-semibold">{source.name}</b>
          {source.global && <Badge variant="grey">Global</Badge>}
        </div>
        <div className="col-start-2 grid grid-cols-1 gap-1">
          {source.description !== "" && <div className={muted}>{source.description}</div>}
          {source.reconnect && <div className="text-warn">{reconnectText}</div>}
          {under(own)}
        </div>
      </div>
      {source.tools.length === 0 ? (
        <div className={`${muted} border-t px-3 py-2`}>No tool is offered.</div>
      ) : (
        <ul aria-label={`Tools of ${named}`}>
          {source.tools.map((t) => {
            const which = { source: source.id, tool: t.name };
            return (
              <li
                key={t.name}
                className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2.5 gap-y-1 border-t p-3"
              >
                <div className="flex h-5 items-center">{oneSwitch(which, `${t.name} of ${named}`, t.on, !source.on)}</div>
                <div className="grid grid-cols-1 content-start gap-1">
                  <b className="font-mono text-xs leading-5 font-semibold break-all">{t.name}</b>
                  {t.description !== "" && <div className={`${muted} text-xs`}>{t.description}</div>}
                  {under(which)}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
