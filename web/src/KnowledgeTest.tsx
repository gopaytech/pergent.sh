// The Test of the knowledge base: it reads one link as a review would and
// shows what came back. The server's texts and the doc are shown as text only.
import { useIsMutating, useMutation } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { useId, useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

import { ApiError, type KnowledgeTestView } from "./api";
import { useWrite } from "./layout/write";
import { ErrorBox, noFill, type Tone } from "./ui";

// askKey marks every request that reaches a source's server (Connect, Test and
// Save). The server takes one of them at a time per person, so their buttons
// wait for each other. It must never hold a value of the form.
export const askKey = ["knowledge-ask"];

const results: [string, string, Tone][] = [
  ["read", "read", "ok"],
  ["failed", "failed", "bad"],
  ["off", "off for this repository", "warn"],
  ["over_limit", "over the limit", "warn"],
  ["ignored", "ignored", "grey"],
  ["dropped", "dropped: the review inputs are too large", "warn"],
];

// resultText is what became of a link, in the words people read.
export function resultText(result: string): string {
  return results.find(([stored]) => stored === result)?.[1] ?? result;
}

// ResultBadge is resultText in the tone of the result. It wraps: one of the
// texts is long.
export function ResultBadge({ result }: { result: string }) {
  return (
    <Badge variant={results.find(([stored]) => stored === result)?.[2] ?? "grey"} className="whitespace-normal">
      {resultText(result)}
    </Badge>
  );
}

// KnowledgeTest has a field for one link and posts it to path. body gives what
// else to send, or a text to show in place of sending anything; it is called
// while rendering too, so it must change nothing. stamp is what the answer
// depends on beside what is sent. A result shows only while what would be sent
// and the stamp are still as they were.
export function KnowledgeTest({
  path,
  body,
  stamp = "",
}: {
  path: string;
  body?: () => Record<string, unknown> | string;
  stamp?: string;
}) {
  const write = useWrite();
  const id = useId();
  const [link, setLink] = useState("");
  const [refused, setRefused] = useState(false);
  const [sentStamp, setSentStamp] = useState(stamp);
  const busy = useIsMutating({ mutationKey: askKey }) > 0;
  const test = useMutation({
    mutationKey: askKey,
    mutationFn: (sent: Record<string, unknown>) => write<KnowledgeTestView>("POST", path, sent),
    // What is sent can hold a header value: drop it with the form.
    gcTime: 0,
  });
  const now = () => {
    const rest = body?.() ?? {};
    return typeof rest === "string" ? rest : { ...rest, link: link.trim() };
  };
  const next = now();
  const current = test.variables !== undefined && JSON.stringify(test.variables) === JSON.stringify(next) && sentStamp === stamp;
  const run = () => {
    if (busy) return;
    const sent = now();
    setRefused(typeof sent === "string");
    setSentStamp(stamp);
    if (typeof sent === "string") test.reset();
    else test.mutate(sent);
  };
  return (
    <div className="grid grid-cols-1 gap-2 wrap-anywhere">
      <Label htmlFor={id}>Test with a link</Label>
      <div className="flex gap-2">
        <Input
          id={id}
          type="text"
          inputMode="url"
          {...noFill}
          spellCheck={false}
          placeholder="https://docs.example.com/pages/123"
          value={link}
          onChange={(e) => setLink(e.target.value)}
          onKeyDown={(e) => {
            if (e.key !== "Enter") return;
            // Enter tests. It does not save the form around the field.
            e.preventDefault();
            run();
          }}
        />
        <Button type="button" variant="outline" disabled={busy} onClick={run}>
          {test.isPending && <LoaderCircle className="animate-spin" aria-hidden="true" />}
          {test.isPending ? "Testing…" : "Test"}
        </Button>
      </div>
      <div className="text-muted-foreground text-sm">Shows what a review would read from this link.</div>
      {refused && typeof next === "string" && <ErrorBox error={new ApiError(0, next)} />}
      {current && test.isError && <ErrorBox error={test.error} />}
      {current && test.isSuccess && <TestResult r={test.data} />}
    </div>
  );
}

function TestResult({ r }: { r: KnowledgeTestView }) {
  const facts = [
    r.source,
    r.tool,
    r.name,
    r.result === "read" ? `${r.chars.toLocaleString("en-US")} characters` : "",
    `${(r.ms / 1000).toFixed(1)} s`,
  ].filter((f) => f !== "");
  return (
    <div className="bg-muted/40 grid grid-cols-1 gap-2 rounded-md border px-3 py-2 text-sm">
      <div className="grid grid-cols-1 gap-1" role="status">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <ResultBadge result={r.result} />
          <span className="text-muted-foreground min-w-0">{facts.join(" · ")}</span>
        </div>
        {r.reason !== "" && <div>{r.reason}</div>}
        {r.result === "ignored" && <div className="text-muted-foreground">No tool reads this link. A review ignores it.</div>}
      </div>
      {r.text !== "" && (
        <pre aria-label="Text of the doc" className="bg-card max-h-60 overflow-auto rounded-md border px-2 py-1.5">
          {r.text}
        </pre>
      )}
    </div>
  );
}
