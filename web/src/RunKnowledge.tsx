// What the lookup in the knowledge base did for a review, on the review's page:
// its note, its calls and its tokens. The texts come from a model or a server:
// they are shown as text only.
import { Card, CardHeader, CardTitle } from "@/components/ui/card";

import type { RunKnowledgeView } from "./api";
import { KnowledgeCalls, lookupTokens } from "./KnowledgeCalls";

const line = "border-t px-4 py-3 text-sm wrap-anywhere";

// RunKnowledge is that card, or nothing for a lookup with nothing to say.
export function RunKnowledge({ knowledge }: { knowledge: RunKnowledgeView }) {
  const { note, calls } = knowledge;
  // The tokens of the run hold these already.
  const tokens = lookupTokens(knowledge.tokens, knowledge.tokensMissing);
  if (note === "" && calls.length === 0 && tokens === "") return null;
  return (
    <Card role="region" aria-label="Knowledge base" className="gap-0 overflow-hidden py-0">
      <CardHeader className="py-3">
        <CardTitle>Knowledge base</CardTitle>
      </CardHeader>
      {note !== "" && <div className={line}>{note}</div>}
      {calls.length > 0 && (
        <div className="border-t">
          <KnowledgeCalls calls={calls} />
        </div>
      )}
      {tokens !== "" && <div className={`${line} text-muted-foreground`}>knowledge-lookup: {tokens}</div>}
    </Card>
  );
}
