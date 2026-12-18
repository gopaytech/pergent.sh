// The Test button of a model entry, in its add and edit forms and on a saved
// entry, and the line that reads its result. The server sends one fixed
// request with the entry's base URL, model and key; the page reads the
// result from the HTTP status alone and never parses the body. Nothing about
// a test is kept: the result lives until the form or the page closes.
import { useMutation } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

import { ApiError, type ModelTestView } from "./api";
import { useWrite } from "./layout/write";
import { ErrorBox } from "./ui";

// networkNote says where the request came from, under every result.
const networkNote = "Sent from the pergent.sh server. Review Jobs may reach the provider by another network path.";

// testVerdict reads a test's result from its status: 2xx passed, 429 a key
// that works but is rate-limited, 401 and 403 a rejected key, 404 a wrong
// model or URL, 5xx the provider's own trouble, 0 the reason no answer came.
export function testVerdict(r: ModelTestView): { tone: "ok" | "warn" | "bad"; text: string } {
  const s = r.status;
  if (s >= 200 && s < 300) return { tone: "ok", text: "Passed" };
  if (s === 429) return { tone: "warn", text: "Key accepted, rate-limited" };
  if (s === 401 || s === 403) return { tone: "bad", text: "Key rejected" };
  if (s === 404) return { tone: "bad", text: "Model or URL not found" };
  if (s >= 500 && s < 600) return { tone: "bad", text: "Provider error, try again later" };
  if (s === 0) {
    const reason = r.reason === "" ? "no answer" : r.reason;
    return { tone: "bad", text: reason.charAt(0).toUpperCase() + reason.slice(1) };
  }
  return { tone: "bad", text: "Failed" };
}

// seconds is a test's time with one decimal, as "1.2 s".
const seconds = (ms: number) => `${(ms / 1000).toFixed(1)} s`;

// ModelTestResult is a test's result: "Passed · 200 · 1.2 s" (or, with no
// answer, "Cannot reach the host · no answer · 30.0 s"), the body when the
// server sent one (admins only), and where the request came from.
export function ModelTestResult({ r }: { r: ModelTestView }) {
  const v = testVerdict(r);
  return (
    <div className="bg-muted/40 grid min-w-0 gap-2 rounded-md border px-3 py-2 text-sm">
      <div className="flex flex-wrap items-center gap-x-1" role="status">
        <Badge variant={v.tone}>{v.text}</Badge>
        <span className="text-muted-foreground">
          {" · "}
          {r.status === 0 ? "no answer" : r.status} · {seconds(r.ms)}
        </span>
      </div>
      {r.body !== "" && (
        <pre aria-label="Response body" className="bg-card max-h-40 overflow-auto rounded-md border px-2 py-1.5 font-mono text-xs break-all whitespace-pre-wrap">
          {r.body}
        </pre>
      )}
      <div className="text-muted-foreground text-xs">{networkNote}</div>
    </div>
  );
}

// ModelTestButton posts a test to path and shows its result under the row
// it sits in. body gives what to send when pressed (nothing for a saved
// entry), or a text to show instead of sending anything. label names the
// button for a screen reader, as "Test <entry>" in a list of entries.
// className places the button in its row. The button and the result are
// children of the caller's row, which must be a flex row that wraps.
export function ModelTestButton({
  path,
  body,
  label,
  className,
}: {
  path: string;
  body?: () => Record<string, unknown> | string;
  label?: string;
  className?: string;
}) {
  const write = useWrite();
  const [problem, setProblem] = useState("");
  const test = useMutation({
    mutationFn: (sent: Record<string, unknown> | undefined) => write<ModelTestView>("POST", path, sent),
    // The closure holds a typed key: drop it with the result, not after 5 minutes.
    gcTime: 0,
  });
  const run = () => {
    const sent = body?.();
    if (typeof sent === "string") {
      test.reset();
      setProblem(sent);
      return;
    }
    setProblem("");
    test.mutate(sent);
  };
  return (
    <>
      <Button
        type="button"
        variant="outline"
        size="sm"
        className={className}
        aria-label={test.isPending ? undefined : label}
        disabled={test.isPending}
        onClick={run}
      >
        {test.isPending && <LoaderCircle className="animate-spin" aria-hidden="true" />}
        {test.isPending ? "Testing…" : "Test"}
      </Button>
      {/* order-last puts the result under the whole row of buttons. */}
      {(problem !== "" || test.isError || test.isSuccess) && (
        <div className="order-last grid w-full basis-full gap-2">
          {problem !== "" && <ErrorBox error={new ApiError(0, problem)} />}
          {test.isError && <ErrorBox error={test.error} />}
          {test.isSuccess && <ModelTestResult r={test.data} />}
        </div>
      )}
    </>
  );
}
