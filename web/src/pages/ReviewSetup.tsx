import { useQuery } from "@tanstack/react-query";

import { ChevronRight } from "lucide-react";

import { cn } from "@/lib/utils";

import { api, type BuiltInRule, type LibrarySkill, type RuleSet, type SwitchOnBody } from "../api";
import BuiltInRulePicker from "../BuiltInRulePicker";
import { countText } from "../Fold";
import { Loading } from "../ui";

// Setup is the review setup a Switch on sends: the skills and rule sets
// (null: the default list) and the built-in rules ([]: none, the default).
export type Setup = { skills: string[] | null; ruleSets: string[] | null; builtInRules: string[] };

// noSetup is the defaults: a Switch on with it sends no setup fields.
export const noSetup: Setup = { skills: null, ruleSets: null, builtInRules: [] };

// setupFields are the body fields of a Switch on for s: only the ones that
// differ from the defaults, so a Switch on with none is the same as before.
export function setupFields(s: Setup): Partial<Pick<SwitchOnBody, "skills" | "ruleSets" | "builtInRules">> {
  return {
    ...(s.skills !== null && { skills: s.skills }),
    ...(s.ruleSets !== null && { ruleSets: s.ruleSets }),
    ...(s.builtInRules.length > 0 && { builtInRules: s.builtInRules }),
  };
}

// setupText says what a Switch on sent: "defaults", or the parts sent, such
// as "2 skills, 1 rule set".
export function setupText(s: Setup): string {
  const parts: string[] = [];
  if (s.skills !== null) parts.push(countText(s.skills.length, "skill"));
  if (s.ruleSets !== null) parts.push(countText(s.ruleSets.length, "rule set"));
  if (s.builtInRules.length > 0) parts.push(countText(s.builtInRules.length, "built-in rule"));
  return parts.length === 0 ? "defaults" : parts.join(", ");
}

// row is one line of the section.
const row = "flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t px-4 py-2.5 text-sm";
const muted = "text-muted-foreground border-t px-4 py-2.5 text-sm";
const box = "accent-primary size-4";

// ListChoice is the default list or a choice of names, for the skills or
// the rule sets. A choice starts from the default list and keeps the
// library's order, whatever order the boxes are ticked in.
function ListChoice({
  label,
  one,
  name,
  names,
  defaults,
  value,
  onChange,
}: {
  label: string;
  // one is what one name is, such as "Skill": each box says "Skill <name>".
  one: string;
  // name groups the 2 radios.
  name: string;
  // names are the ones that can be chosen, in the library's order.
  names: string[];
  // defaults are the names on the default list.
  defaults: string[];
  value: string[] | null;
  onChange: (v: string[] | null) => void;
}) {
  const toggle = (n: string, tick: boolean) => onChange(names.filter((x) => (x === n ? tick : (value ?? []).includes(x))));
  return (
    <div role="group" aria-label={label}>
      <div className={row}>
        <span className="w-28 shrink-0 font-medium">{label}</span>
        <label className="flex items-center gap-2">
          <input type="radio" className={box} name={name} checked={value === null} onChange={() => onChange(null)} />
          Default list ({defaults.length > 0 ? defaults.join(", ") : "none"})
        </label>
        <label className="flex items-center gap-2">
          <input
            type="radio"
            className={box}
            name={name}
            checked={value !== null}
            onChange={() => onChange(names.filter((n) => defaults.includes(n)))}
          />
          Choose
        </label>
      </div>
      {value !== null && (
        <div className="flex flex-wrap gap-x-4 gap-y-1.5 px-4 pb-2.5 text-sm">
          {names.length === 0 && <span className="text-muted-foreground">The library has none.</span>}
          {/* The server refuses an empty choice: none is not a list. Switch on
              is off until one is ticked. */}
          {names.length > 0 && value.length === 0 && <span className="text-muted-foreground">Tick at least one.</span>}
          {names.map((n) => (
            <label key={n} className="flex items-center gap-2">
              <input
                type="checkbox"
                className={box}
                aria-label={`${one} ${n}`}
                checked={value.includes(n)}
                onChange={(e) => toggle(n, e.target.checked)}
              />
              {n}
            </label>
          ))}
        </div>
      )}
    </div>
  );
}

// ReviewSetup is the Add repository page's "Review setup (optional)": the
// skills, rule sets and built-in rules every Switch on from the page sends.
// It reads the Settings tab's lists, under the same keys. With no default
// skills it starts open, since a repository switched on with the defaults
// then has no skills; otherwise it starts folded, with the default lists in
// one line. builtInRulesOff is why reviews would leave chosen built-in rules
// out ("" when they use them).
export function ReviewSetup({ value, onChange, builtInRulesOff }: { value: Setup; onChange: (s: Setup) => void; builtInRulesOff: string }) {
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  const ruleLibrary = useQuery({ queryKey: ["rule-sets"], queryFn: () => api.get<RuleSet[]>("/api/rule-sets") });
  const builtIns = useQuery({ queryKey: ["built-in-rules"], queryFn: () => api.get<BuiltInRule[]>("/api/built-in-rules") });
  const defaultSkills = (library.data ?? []).filter((s) => s.inDefaults).map((s) => s.name);
  const defaultRuleSets = (ruleLibrary.data ?? []).filter((x) => x.inDefaults).map((x) => x.name);
  // A config-file rule set is named in the config file: only the ones
  // written in the dashboard are offered, as on the Settings tab.
  const offeredRuleSets = (ruleLibrary.data ?? []).filter((x) => x.source === "dashboard").map((x) => x.name);
  const noDefaults = library.isSuccess && defaultSkills.length === 0;
  const chosen = setupText(value);
  const summary =
    chosen !== "defaults"
      ? chosen
      : library.isSuccess && ruleLibrary.isSuccess
        ? `Default: ${countText(defaultSkills.length, "skill")}, ${countText(defaultRuleSets.length, "rule set")}`
        : "";
  return (
    <details className="group/setup border-b" open={noDefaults}>
      <summary className="flex cursor-pointer list-none items-center gap-2 px-4 py-3 text-sm [&::-webkit-details-marker]:hidden">
        <ChevronRight className="text-muted-foreground size-4 shrink-0 transition-transform group-open/setup:rotate-90" aria-hidden="true" />
        <span className="font-medium">Review setup (optional)</span>
        {summary !== "" && <span className="text-muted-foreground min-w-0 truncate">{summary}</span>}
      </summary>
      <div className="text-muted-foreground px-4 pb-2.5 text-sm">
        Every repository you switch on from this page gets this setup. Claim and Resume do not change it. You can change it
        later on the repository&apos;s Settings tab.
      </div>
      {library.isPending ? (
        <Loading />
      ) : library.isError ? (
        <div className={muted}>The skills can&apos;t be read now. A repository you switch on gets the default skills.</div>
      ) : (
        <ListChoice
          label="Skills"
          one="Skill"
          name="setup-skills"
          names={library.data.map((s) => s.name)}
          defaults={defaultSkills}
          value={value.skills}
          onChange={(skills) => onChange({ ...value, skills })}
        />
      )}
      {ruleLibrary.isPending ? (
        <Loading />
      ) : ruleLibrary.isError ? (
        <div className={muted}>The rule sets can&apos;t be read now. A repository you switch on gets the default rule sets.</div>
      ) : (
        <ListChoice
          label="Rule sets"
          one="Rule set"
          name="setup-rule-sets"
          names={offeredRuleSets}
          defaults={defaultRuleSets}
          value={value.ruleSets}
          onChange={(ruleSets) => onChange({ ...value, ruleSets })}
        />
      )}
      <div className={cn(row, "font-medium")}>Built-in rules</div>
      {builtInRulesOff !== "" && (
        <div className={cn("text-muted-foreground px-4 pb-2.5 text-sm", value.builtInRules.length > 0 && "text-bad")}>{builtInRulesOff}</div>
      )}
      {builtIns.isPending ? (
        <Loading />
      ) : builtIns.isError ? (
        <div className={muted}>The built-in rules can&apos;t be read now. A repository you switch on gets none.</div>
      ) : (
        <div className="border-t">
          <BuiltInRulePicker
            rules={builtIns.data}
            selected={value.builtInRules}
            disabled={false}
            onChange={(builtInRules) => onChange({ ...value, builtInRules })}
          />
        </div>
      )}
    </details>
  );
}
