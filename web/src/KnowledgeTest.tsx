// The Test of the knowledge base: a model looks up the docs of a typed text, as
// before a review, and the page shows what it called and what a review would
// get. The texts of a model, a server or a doc are shown as text only.
import { useIsMutating, useMutation } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";

import { ApiError, type KnowledgeTestView } from "./api";
import { KnowledgeCalls, lookupTokens } from "./KnowledgeCalls";
import { useWrite } from "./layout/write";
import { ErrorBox, noFill } from "./ui";

// askKey marks every request that reaches a source's server (Connect, Test and
// Save). The server takes one of them at a time per person, so their buttons
// wait for each other. It must never hold a value of the form.
export const askKey = ["knowledge-ask"];

// KnowledgeTest has a field for a text and posts it to path. body gives what
// else to send, or a text to show in place of sending anything; it is called
// while rendering too, so it must change nothing. stamp is what the answer
// depends on beside what is sent. An answer shows only while what would be sent
// and the stamp are still as they were. off disables the button: no new Test can
// be made now, and one that runs goes on.
export function KnowledgeTest({
  path,
  body,
  stamp = "",
  off = false,
}: {
  path: string;
  body?: () => Record<string, unknown> | string;
  stamp?: string;
  off?: boolean;
}) {
  const write = useWrite();
  const id = useId();
  const [text, setText] = useState("");
  const [refused, setRefused] = useState(false);
  const [sentStamp, setSentStamp] = useState(stamp);
  const busy = useIsMutating({ mutationKey: askKey }) > 0;
  // A Test can take 2 minutes and uses tokens: it ends when the page is left.
  // Nothing else on the page limits its time.
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  const test = useMutation({
    mutationKey: askKey,
    mutationFn: (sent: Record<string, unknown>) => {
      request.current = new AbortController();
      return write<KnowledgeTestView>("POST", path, sent, request.current.signal);
    },
    // What is sent can hold a header value: drop it with the form.
    gcTime: 0,
  });
  const now = () => {
    const rest = body?.() ?? {};
    return typeof rest === "string" ? rest : { ...rest, text };
  };
  const next = now();
  const current = test.variables !== undefined && JSON.stringify(test.variables) === JSON.stringify(next) && sentStamp === stamp;
  const run = () => {
    const sent = now();
    setRefused(typeof sent === "string");
    setSentStamp(stamp);
    if (typeof sent === "string") test.reset();
    else test.mutate(sent);
  };
  return (
    <div className="grid grid-cols-1 gap-2 wrap-anywhere">
      <Label htmlFor={id}>Type what an MR description would say</Label>
      <Textarea
        id={id}
        className="max-h-60"
        {...noFill}
        aria-describedby={`${id}-hint`}
        value={text}
        onChange={(e) => setText(e.target.value)}
      />
      <div id={`${id}-hint`} className="text-muted-foreground text-sm">
        Sends this text to the model and uses tokens. It can take 2 minutes.
      </div>
      <div>
        <Button type="button" variant="outline" size="sm" disabled={busy || off} onClick={run}>
          {test.isPending && <LoaderCircle className="animate-spin" aria-hidden="true" />}
          {test.isPending ? "Testing…" : "Test"}
        </Button>
      </div>
      {refused && typeof next === "string" && <ErrorBox error={new ApiError(0, next)} />}
      {current && test.isError && <ErrorBox error={test.error} />}
      {current && test.isSuccess && <TestResult r={test.data} />}
      {/* Else a change during a long Test would hide how it ended with no word. */}
      {!current && (test.isSuccess || test.isError) && (
        <div className="text-muted-foreground text-sm" role="status">
          Something changed since this Test, so its {test.isError ? "error" : "answer"} is not shown.
        </div>
      )}
    </div>
  );
}

function TestResult({ r }: { r: KnowledgeTestView }) {
  const facts = [r.entry, `${(r.ms / 1000).toFixed(1)} s`, lookupTokens(r.tokens, r.tokensMissing)].filter((f) => f !== "");
  return (
    <div className="bg-muted/40 grid grid-cols-1 gap-3 rounded-md border px-3 py-2 text-sm">
      <div className="grid grid-cols-1 gap-1" role="status">
        <div className="text-muted-foreground">{facts.join(" · ")}</div>
        {r.note !== "" && <div>{r.note}</div>}
      </div>
      {r.calls.length > 0 && (
        <div className="bg-card overflow-hidden rounded-md border">
          <KnowledgeCalls calls={r.calls} />
        </div>
      )}
      {r.docs.length > 0 && (
        <section className="grid grid-cols-1 gap-2" aria-label="What a review would get">
          <div className="font-semibold">What a review would get</div>
          {r.docs.map((d, i) => (
            <div key={i} className="grid grid-cols-1 gap-1">
              <div>
                {d.name}
                <span className="text-muted-foreground">
                  {" · "}
                  {d.source} · {d.tool}
                </span>
              </div>
              <pre
                role="group"
                aria-label={`Text of ${d.name}`}
                tabIndex={0}
                className="bg-card focus-visible:ring-ring/50 max-h-60 overflow-auto rounded-md border px-2 py-1.5 outline-none focus-visible:ring-[3px]"
              >
                {d.text}
              </pre>
            </div>
          ))}
        </section>
      )}
    </div>
  );
}
