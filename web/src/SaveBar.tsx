import { Button } from "@/components/ui/button";

// SaveBar sticks to the bottom of the window while the draft differs from
// what is saved, so Save is never far away. A problem takes the place of the
// text and is read out as an alert.
export default function SaveBar({
  problem,
  busy,
  onDiscard,
  onSave,
}: {
  problem: string;
  busy: boolean;
  onDiscard: () => void;
  onSave: () => void;
}) {
  return (
    <div
      className="border-primary bg-card sticky bottom-4 z-5 my-4 flex items-center gap-2 rounded-xl border py-2.5 pr-3 pl-4 text-sm shadow-lg"
      role="region"
      aria-label="Unsaved changes"
    >
      {problem ? (
        <span className="text-bad min-w-0 grow" role="alert">
          {problem}
        </span>
      ) : (
        <span className="min-w-0 grow">You have unsaved changes to the settings above.</span>
      )}
      <Button type="button" variant="outline" size="sm" disabled={busy} onClick={onDiscard}>
        Discard
      </Button>
      <Button type="button" size="sm" disabled={busy} onClick={onSave}>
        Save
      </Button>
    </div>
  );
}
