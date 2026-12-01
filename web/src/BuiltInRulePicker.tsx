import type { BuiltInRule } from "./api";
import CheckList from "./CheckList";
import Markdown from "./MarkdownLazy";

// BuiltInRulePicker enables pergent's built-in rules for a repository. It is
// a CheckList of the rules: each row opens to its globs and text.
// Each rule adds its text to the runs on its files, so the fewer the better.
// The list keeps pergent's order (the order of rules).
export default function BuiltInRulePicker({
  rules,
  selected,
  disabled,
  onChange,
}: {
  rules: BuiltInRule[];
  selected: string[];
  disabled: boolean;
  onChange: (names: string[]) => void;
}) {
  return (
    <CheckList
      items={rules}
      nameOf={(r) => r.name}
      selected={selected}
      disabled={disabled}
      onChange={onChange}
      noun={{ one: "built-in rule", many: "built-in rules" }}
      placeholder="Search by name or glob, such as go or *.yaml"
      matches={(r, q) => r.name.toLowerCase().includes(q) || r.paths.some((p) => p.toLowerCase().includes(q))}
      summary={(r) => (
        <span className="flex min-w-0 grow flex-wrap gap-x-2 gap-y-1">
          {r.paths.map((p) => (
            <code key={p} className="text-muted-foreground font-mono text-xs">
              {p}
            </code>
          ))}
        </span>
      )}
      detail={(r) => <Markdown text={r.rule} />}
      rowData={(r) => ({ "data-built-in": r.name })}
    />
  );
}
