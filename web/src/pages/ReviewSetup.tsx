import { useQuery } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { api, type BuiltInRule, type LibrarySkill, type SwitchOnBody } from "../api";
import BuiltInRulePicker from "../BuiltInRulePicker";
import CheckList from "../CheckList";
import { countText } from "../Fold";
import { Loading } from "../ui";
import { StepCard } from "./StepCard";

// Setup is the review setup a Switch on sends: the skills (null: the default
// list) and the built-in rules ([]: none, the default). Rule sets are not
// chosen here: a repository gets the default rule sets.
export type Setup = { skills: string[] | null; builtInRules: string[] };

// noSetup is the defaults: a Switch on with it sends no setup fields.
export const noSetup: Setup = { skills: null, builtInRules: [] };

// noSkillsText is why Switch on is off: no skill would be on.
export const noSkillsText = "Tick at least one skill in Review setup.";

// setupFields are the body fields of a Switch on for s: only the ones that
// differ from the defaults, so a Switch on with none is the same as before.
export function setupFields(s: Setup): Partial<Pick<SwitchOnBody, "skills" | "builtInRules">> {
  return {
    ...(s.skills !== null && { skills: s.skills }),
    ...(s.builtInRules.length > 0 && { builtInRules: s.builtInRules }),
  };
}

// setupText says what a Switch on sent: "defaults", or the parts sent, such
// as "2 skills, 1 built-in rule".
export function setupText(s: Setup): string {
  const parts: string[] = [];
  if (s.skills !== null) parts.push(countText(s.skills.length, "skill"));
  if (s.builtInRules.length > 0) parts.push(countText(s.builtInRules.length, "built-in rule"));
  return parts.length === 0 ? "defaults" : parts.join(", ");
}

// row is one line of the section.
const row = "flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t px-5 py-2.5 text-sm";
const muted = "text-muted-foreground border-t px-5 py-2.5 text-sm";

// skillNoun names what the skills list holds.
const skillNoun = { one: "skill", many: "skills" };

// sameNames says whether a and b hold the same names, in any order.
const sameNames = (a: string[], b: string[]) => a.length === b.length && a.every((n) => b.includes(n));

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
// skills and built-in rules every Switch on from the page sends. The skills
// are a list with the default ones ticked; ticks that are the default list
// again are kept as "the default list" (null). Folded, it shows what a
// Switch on would use as chips; Edit opens the choices, which stay mounted
// while folded, only hidden.
// With no default skills it starts open, since a repository switched on
// with the defaults then has no skills. builtInRulesOff is why reviews would
// leave chosen built-in rules out ("" when they use them).
export function ReviewSetup({ value, onChange, builtInRulesOff }: { value: Setup; onChange: (s: Setup) => void; builtInRulesOff: string }) {
  const library = useQuery({ queryKey: ["skills"], queryFn: () => api.get<LibrarySkill[]>("/api/skills") });
  const builtIns = useQuery({ queryKey: ["built-in-rules"], queryFn: () => api.get<BuiltInRule[]>("/api/built-in-rules") });
  const defaultSkills = (library.data ?? []).filter((s) => s.inDefaults).map((s) => s.name);
  const noDefaults = library.isSuccess && defaultSkills.length === 0;
  // null until Edit is pressed: open while there are no default skills.
  const [opened, setOpened] = useState<boolean | null>(null);
  const open = opened ?? noDefaults;
  const body = useId();
  const usingDefaults = value.skills === null && value.builtInRules.length === 0;
  // What a Switch on would use, for the chips; null for a list not read yet.
  const skills = value.skills ?? (library.isSuccess ? defaultSkills : null);
  const read = library.isSuccess || value.skills !== null;
  const waiting = library.isPending;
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
          <>
            <div className={cn(row, "font-medium")}>Skills</div>
            <CheckList
              items={library.data}
              nameOf={(s) => s.name}
              selected={value.skills ?? defaultSkills}
              disabled={false}
              onChange={(names) => onChange({ ...value, skills: sameNames(names, defaultSkills) ? null : names })}
              noun={skillNoun}
              placeholder="Search skills"
              matches={(s, q) => s.name.toLowerCase().includes(q)}
              summary={(s) =>
                s.inDefaults ? (
                  <Badge variant="outline" className="text-muted-foreground font-normal">
                    default
                  </Badge>
                ) : null
              }
            />
          </>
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
