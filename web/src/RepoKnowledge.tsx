// The knowledge base of one repository, on its settings page: the sources of
// its owner team with a switch for each source and tool, and a Test with a
// link. A switch saves at once. The texts of a source are shown as text only.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, type ReactNode } from "react";

import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";

import { api, paths, type KnowledgeSwitchInput, type RepoKnowledgeSourceView, type RepoKnowledgeView } from "./api";
import { KnowledgeTest } from "./KnowledgeTest";
import { useWrite } from "./layout/write";
import { ErrorBox, Loading, focusLost } from "./ui";

const line = "The review reads the docs linked in the MR description from these sources. Nothing is searched or stored.";

const muted = "text-muted-foreground";

// Press is one press of a switch: which one, what was asked, and all that is
// off then.
type Press = KnowledgeSwitchInput & { on: boolean; off: KnowledgeSwitchInput[] };

const same = (a: KnowledgeSwitchInput, b: KnowledgeSwitchInput) => a.source === b.source && a.tool === b.tool;

// switchesOf are all switches of the view; tool "" is the source's own.
const switchesOf = (v: RepoKnowledgeView) =>
  v.sources.flatMap((s) => [
    { source: s.id, tool: "", on: s.on },
    ...s.tools.map((t) => ({ source: s.id, tool: t.name, on: t.on })),
  ]);

// offAfter is all that is off once pressed is set to on. The server takes the
// whole list, also the tools of a source that is off.
const offAfter = (v: RepoKnowledgeView, pressed: KnowledgeSwitchInput, on: boolean) =>
  switchesOf(v)
    .filter((s) => !(same(s, pressed) ? on : s.on))
    .map(({ source, tool }) => ({ source, tool }));

export function RepoKnowledge({ instance, project }: { instance: string; project: string }) {
  const write = useWrite();
  const client = useQueryClient();
  const queryKey = ["repo-knowledge", instance, project];
  const knowledge = useQuery({ queryKey, queryFn: () => api.get<RepoKnowledgeView>(paths.apiRepoKnowledge(instance, project)) });
  const save = useMutation({
    mutationFn: ({ off }: Press) => write<RepoKnowledgeView>("PUT", paths.apiRepoKnowledge(instance, project), { off }),
    // A read that started before the save must not replace its answer.
    onMutate: () => client.cancelQueries({ queryKey }),
    onSuccess: (view) => client.setQueryData(queryKey, view),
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
    if (save.isPending || el === null) return;
    pressed.current = null;
    // The person may have scrolled away: the focus must not pull the page back.
    if (focusLost(el)) (el.isConnected ? el : box.current)?.focus({ preventScroll: true });
  }, [save.isPending, save.submittedAt]);

  const v = knowledge.data;
  const press = (which: KnowledgeSwitchInput, on: boolean, el: HTMLInputElement) => {
    if (!v) return;
    pressed.current = el;
    save.mutate({ ...which, on, off: offAfter(v, which, on) });
  };
  // The error of a refused save shows at the switch that was pressed, and
  // above the list when that switch is gone.
  const refused = save.isError ? save.variables : undefined;
  const refusedShown = !!refused && !!v && switchesOf(v).some((s) => same(s, refused));
  const oneSwitch = (which: KnowledgeSwitchInput, label: string, on: boolean, locked: boolean) => (
    <Switch
      aria-label={label}
      // While its save runs, a switch shows what was asked.
      checked={save.isPending && same(which, save.variables) ? save.variables.on : on}
      disabled={locked || !v?.canEdit || save.isPending}
      onChange={(e) => press(which, e.target.checked, e.target)}
    />
  );
  const under = (which: KnowledgeSwitchInput) => (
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
      <p className={muted}>{line}</p>
      {knowledge.isPending && <Loading />}
      {knowledge.isError && <ErrorBox error={knowledge.error} onRetry={() => void knowledge.refetch()} />}
      {v && (
        <>
          {v.team && (
            <div>
              {v.sources.length > 0
                ? `These sources come from the owner team, ${v.team.name}.`
                : `The owner team, ${v.team.name}, has no source, so a review reads no linked doc.`}
            </div>
          )}
          {!v.canEdit && v.team && v.sources.length > 0 && (
            <div>Only admins and maintainers of team {v.team.name} can change these switches.</div>
          )}
          {v.imageNote !== "" && <div className="text-warn rounded-md border px-3 py-2">{v.imageNote}</div>}
          {refused && !refusedShown && <ErrorBox error={save.error} />}
          {v.sources.map((s) => (
            <Source key={s.id} source={s} oneSwitch={oneSwitch} under={under} />
          ))}
          {v.note !== "" ? (
            <div className="bg-muted/40 rounded-md border px-3 py-2">{v.note}</div>
          ) : (
            v.canEdit &&
            v.sources.length > 0 && (
              // A switch changes what a Test reads: an old result goes.
              <KnowledgeTest path={paths.apiRepoKnowledgeTest(instance, project)} stamp={JSON.stringify(v.sources)} />
            )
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
  oneSwitch: (which: KnowledgeSwitchInput, label: string, on: boolean, locked: boolean) => ReactNode;
  under: (which: KnowledgeSwitchInput) => ReactNode;
}) {
  const own = { source: source.id, tool: "" };
  return (
    <div className="rounded-lg border" role="group" aria-label={source.name}>
      <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2.5 gap-y-1 p-3">
        <div className="flex h-5 items-center">{oneSwitch(own, source.name, source.on, false)}</div>
        <div className="flex flex-wrap items-center gap-2">
          <b className="min-w-0 font-semibold">{source.name}</b>
          {source.global && <Badge variant="grey">Global</Badge>}
        </div>
        <div className="col-start-2 grid grid-cols-1 gap-1">
          {source.description !== "" && <div className={muted}>{source.description}</div>}
          {under(own)}
        </div>
      </div>
      {source.tools.length === 0 ? (
        <div className={`${muted} border-t px-3 py-2`}>No tool is offered.</div>
      ) : (
        <ul aria-label={`Tools of ${source.name}`}>
          {source.tools.map((t) => {
            const which = { source: source.id, tool: t.name };
            return (
              <li
                key={t.name}
                className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2.5 gap-y-1 border-t p-3 md:grid-cols-[auto_minmax(0,2fr)_minmax(0,3fr)]"
              >
                <div className="flex h-5 items-center">{oneSwitch(which, `${t.name} of ${source.name}`, t.on, !source.on)}</div>
                <div className="grid grid-cols-1 content-start gap-1">
                  <b className="font-mono text-xs leading-5 font-semibold break-all">{t.name}</b>
                  {t.description !== "" && <div className={`${muted} text-xs`}>{t.description}</div>}
                  {under(which)}
                </div>
                <div className={`${muted} col-start-2 text-xs md:col-start-3`}>
                  <div>Reads links like</div>
                  {t.patterns.map((p, i) => (
                    <div key={i} className="font-mono break-all">
                      {p}
                    </div>
                  ))}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
