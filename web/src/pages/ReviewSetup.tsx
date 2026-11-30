import { useQuery } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { api, type BuiltInRule, type LibrarySkill, type RuleSet, type SwitchOnBody } from "../api";
import BuiltInRulePicker from "../BuiltInRulePicker";
import { countText } from "../Fold";
import { Loading } from "../ui";
import { StepCard } from "./StepCard";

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
const row = "flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t px-5 py-2.5 text-sm";
const muted = "text-muted-foreground border-t px-5 py-2.5 text-sm";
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
        <div className="flex flex-wrap gap-x-4 gap-y-1.5 px-5 pb-2.5 text-sm">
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

// chipMax is the most chips one kind shows when the setup is folded; the
// rest are counted in one "+N more" chip.
const chipMax = 6;

// Chips are the folded setup's chips for one kind, such as "Skill: a". names
// null is a list that can't be read: the unread chip says what is used then.
// none is the chip for an empty list, "" for no chip.
function Chips({ label, names, unread, none }: { label: string; names: string[] | null; unread: string; none: string }) {
  if (names === null) return <SetupChip muted>{unread}</SetupChip>;
  if (names.length === 0) return none === "" ? null : <SetupChip muted>{none}</SetupChip>;
  return (
    <>
      {names.slice(0, chipMax).map((n) => (
        <SetupChip key={n}>
          {label}: {n}
        </SetupChip>
      ))}
      {names.length > chipMax && <SetupChip muted>+{names.length - chipMax} more</SetupChip>}
    </>
  );
}

function SetupChip({ muted = false, children }: { muted?: boolean; children: ReactNode }) {
  return (
    <li>
      <Badge variant={muted ? "outline" : "secondary"} className={cn("font-normal", muted && "text-muted-foreground")}>
        {children}
      </Badge>
    </li>
  );
}

// ReviewSetup is step 2 of the Add repository page, "Review setup": the
// skills, rule sets and built-in rules every Switch on from the page sends.
// It reads the Settings tab's lists, under the same keys. Folded, it shows
// what a Switch on would use as chips (the default lists, or the choice);
// Edit opens the choices, which stay mounted while folded, only hidden.
// With no default skills it starts open, since a repository switched on
// with the defaults then has no skills. builtInRulesOff is why reviews would
// leave chosen built-in rules out ("" when they use them).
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
  // null until Edit is pressed: open while there are no default skills.
  const [opened, setOpened] = useState<boolean | null>(null);
  const open = opened ?? noDefaults;
  const body = useId();
  const usingDefaults = value.skills === null && value.ruleSets === null && value.builtInRules.length === 0;
  // What a Switch on would use, for the chips; null for a list not read yet.
  const skills = value.skills ?? (library.isSuccess ? defaultSkills : null);
  const sets = value.ruleSets ?? (ruleLibrary.isSuccess ? defaultRuleSets : null);
  const read = (library.isSuccess || value.skills !== null) && (ruleLibrary.isSuccess || value.ruleSets !== null);
  const waiting = library.isPending || ruleLibrary.isPending;
  return (
    <StepCard
      step={2}
      title="Review setup"
      className="gap-0 overflow-hidden pb-0"
      action={
        <Button type="button" variant="outline" size="sm" aria-expanded={open} aria-controls={body} onClick={() => setOpened(!open)}>
          {open ? "Done" : "Edit"}
        </Button>
      }
    >
      {!open && (
        <div className="grid gap-2.5 px-5 pt-4 pb-5">
          {waiting && !read ? (
            <div className="text-muted-foreground text-[13px]">Reading the setup…</div>
          ) : (
            <ul aria-label="Chosen setup" className="flex flex-wrap gap-1.5">
              <Chips label="Skill" names={skills} unread="Skills: the default list" none="No skills" />
              <Chips label="Rules" names={sets} unread="Rule sets: the default list" none="No rule sets" />
              <Chips label="Built-in rule" names={value.builtInRules} unread="" none="" />
            </ul>
          )}
          <div className="text-muted-foreground text-[13px]">
            {usingDefaults ? "The default setup. " : ""}It applies to every repository you switch on below.
          </div>
        </div>
      )}
      <div id={body} hidden={!open} className="pt-4">
        <div className="text-muted-foreground px-5 pb-4 text-[13px]">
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
          <div className={cn("text-muted-foreground px-5 pb-2.5 text-sm", value.builtInRules.length > 0 && "text-bad")}>{builtInRulesOff}</div>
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
      </div>
    </StepCard>
  );
}
