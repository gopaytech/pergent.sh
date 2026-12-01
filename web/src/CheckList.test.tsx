import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState, type ReactNode } from "react";
import { describe, expect, it } from "vitest";

import CheckList from "./CheckList";

const items = ["a", "b"];

// Host keeps the state the page keeps, so a change shows in the list.
function Host({
  value = [] as string[],
  onChange,
  summary = () => null,
}: {
  value?: string[];
  onChange?: (v: string[]) => void;
  summary?: (t: string) => ReactNode;
}) {
  const [v, setV] = useState(value);
  return (
    <CheckList
      items={items}
      nameOf={(t) => t}
      selected={v}
      disabled={false}
      onChange={(next) => {
        setV(next);
        onChange?.(next);
      }}
      noun={{ one: "skill", many: "skills" }}
      placeholder="Search skills"
      matches={(t, q) => t.includes(q)}
      summary={summary}
    />
  );
}

describe("CheckList", () => {
  it("names its parts after the noun", () => {
    render(<Host value={["a"]} />);
    expect(screen.getByRole("group", { name: "Enable skills" })).toBeInTheDocument();
    expect(screen.getByRole("searchbox", { name: "Search skills" })).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "Skill a" })).toBeChecked();
    const others = within(screen.getByRole("list", { name: "Skills not enabled" }));
    expect(others.getByRole("listitem", { name: "b" })).toBeInTheDocument();
    expect(screen.getByText("1 of 2 enabled")).toBeInTheDocument();
  });

  it("shows a row with no detail as a plain line with its summary", () => {
    render(<Host summary={(t) => (t === "a" ? <span>default</span> : null)} />);
    const a = screen.getByRole("listitem", { name: "a" });
    expect(within(a).getByText("default")).toBeInTheDocument();
    expect(a.querySelector("details")).toBeNull();
  });

  it("says No skill is enabled. and Every skill is enabled.", () => {
    const { unmount } = render(<Host />);
    expect(screen.getByText("No skill is enabled.")).toBeInTheDocument();
    unmount();
    render(<Host value={["a", "b"]} />);
    expect(screen.getByText("Every skill is enabled.")).toBeInTheDocument();
  });

  it("keeps the items' order on change", async () => {
    let last: string[] = [];
    render(<Host value={["b"]} onChange={(v) => (last = v)} />);
    await userEvent.click(screen.getByRole("checkbox", { name: "Skill a" }));
    expect(last).toEqual(["a", "b"]);
  });
});
