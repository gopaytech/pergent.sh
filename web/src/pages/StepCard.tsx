import { useId, type ReactNode } from "react";

import { Card } from "@/components/ui/card";
import { cn } from "@/lib/utils";

// StepCard is one numbered step of a page that is done in steps, such as Add
// repository: a card named by its title, with the step's number in front and
// an optional action (a button) on the right of the title. The number is
// only a picture: the title names the card.
export function StepCard({
  step,
  title,
  action,
  className,
  children,
}: {
  step: number;
  title: string;
  action?: ReactNode;
  className?: string;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <Card role="region" aria-labelledby={id} className={cn("gap-4 py-5", className)}>
      <div className="flex items-center gap-3 px-5">
        <span
          aria-hidden="true"
          className="bg-primary/10 text-primary inline-flex size-6 shrink-0 items-center justify-center rounded-full text-xs font-semibold"
        >
          {step}
        </span>
        <h2 id={id} className="min-w-0 grow text-[15px] leading-tight font-semibold">
          {title}
        </h2>
        {action}
      </div>
      {children}
    </Card>
  );
}
