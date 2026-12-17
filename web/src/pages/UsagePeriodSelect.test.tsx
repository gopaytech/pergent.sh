import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { UsagePeriod } from "../usageState";
import { periodText, UsagePeriodSelect } from "./UsagePeriodSelect";

// The clock is 01:00 on 18 Dec in UTC+7, which is still 17 Dec in UTC.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-18T01:00:00+07:00"));
});
afterEach(() => vi.useRealTimers());

function setup(period: UsagePeriod) {
  const onChange = vi.fn();
  const view = render(<UsagePeriodSelect period={period} onChange={onChange} />);
  const menu = screen.getByRole("combobox", { name: "Period" });
  return { onChange, menu, container: view.container };
}
const field = (name: string) => screen.getByLabelText(name) as HTMLInputElement;

describe("periodText", () => {
  it.each<[string, UsagePeriod, string]>([
    ["the last days", { days: 30 }, "the last 30 days"],
    ["dates in one year", { from: "2026-12-01", to: "2026-12-15" }, "1 Dec to 15 Dec 2026"],
    ["one day", { from: "2026-12-12", to: "2026-12-12" }, "12 Dec 2026"],
    ["over a new year", { from: "2026-12-20", to: "2027-01-05" }, "20 Dec 2026 to 5 Jan 2027"],
  ])("%s", (_name, p, want) => {
    expect(periodText(p)).toBe(want);
  });
});

describe("UsagePeriodSelect", () => {
  it("has the 3 periods and Custom dates", () => {
    const { menu } = setup({ days: 30 });
    expect([...(menu as HTMLSelectElement).options].map((o) => o.text)).toEqual(["Last 7 days", "Last 30 days", "Last 90 days", "Custom dates"]);
    expect(menu).toHaveValue("30");
    expect(screen.queryByLabelText("From")).toBeNull();
  });

  it("a period from the menu calls onChange", () => {
    const { menu, onChange } = setup({ days: 30 });
    fireEvent.change(menu, { target: { value: "7" } });
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ days: 7 });
  });

  it("Custom dates shows the dates of the current period and calls nothing yet", () => {
    const { menu, onChange } = setup({ days: 30 });
    fireEvent.change(menu, { target: { value: "custom" } });
    expect(menu).toHaveValue("custom");
    expect(field("From").value).toBe("2026-11-18");
    expect(field("To").value).toBe("2026-12-17");
    expect(onChange).not.toHaveBeenCalled();
    fireEvent.change(menu, { target: { value: "30" } });
    expect(screen.queryByLabelText("From")).toBeNull();
    expect(onChange).not.toHaveBeenCalled();
  });

  it("chosen dates show in the fields", () => {
    const { menu } = setup({ from: "2026-12-01", to: "2026-12-15" });
    expect(menu).toHaveValue("custom");
    expect(field("From").value).toBe("2026-12-01");
    expect(field("To").value).toBe("2026-12-15");
  });

  it("To cannot go past today in UTC", () => {
    setup({ from: "2026-12-01", to: "2026-12-15" });
    expect(field("To")).toHaveAttribute("max", "2026-12-17");
  });

  it("a right pair calls onChange once", () => {
    const { onChange } = setup({ from: "2026-12-01", to: "2026-12-15" });
    fireEvent.change(field("From"), { target: { value: "2026-12-05" } });
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ from: "2026-12-05", to: "2026-12-15" });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each([
    ["From after To", "From", "2026-12-16", "From must be on or before To."],
    ["To after today", "To", "2026-12-18", "To cannot be after today (UTC)."],
    ["more than 90 days", "From", "2026-09-01", "Choose at most 90 days."],
  ])("a wrong pair calls nothing and says why: %s", (_name, name, value, problem) => {
    const { onChange } = setup({ from: "2026-12-01", to: "2026-12-15" });
    fireEvent.change(field(name), { target: { value } });
    expect(onChange).not.toHaveBeenCalled();
    expect(field(name).value).toBe(value);
    expect(screen.getByRole("alert")).toHaveTextContent(problem);
  });

  it("has no style attribute", () => {
    const { menu, container } = setup({ days: 30 });
    fireEvent.change(menu, { target: { value: "custom" } });
    fireEvent.change(field("From"), { target: { value: "2026-12-30" } });
    expect(container.querySelector("[style]")).toBeNull();
  });
});
