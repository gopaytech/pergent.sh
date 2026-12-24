import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { KnowledgeSources } from "./KnowledgeSources";
import { fakeApi } from "./test/fakeApi";
import { knowledgeGlobal, knowledgeTeam, knowledgeTeamViewer, maintainer, sourceTracker, viewer } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const line = "The review reads the docs linked in the MR description from these sources. Nothing is searched or stored.";
const source = (name: string) => screen.findByRole("group", { name });

describe("KnowledgeSources", () => {
  it("lists the global sources with their tools and health", async () => {
    const broken = { ...sourceTracker, headerBroken: true };
    fakeApi({ "GET /api/admin/knowledge": { body: { ...knowledgeGlobal, sources: [knowledgeGlobal.sources[0], broken] } } });
    const { container } = renderPart(<KnowledgeSources scope="global" />);
    const wiki = await source("Team wiki");
    expect(screen.getByText(line)).toBeInTheDocument();
    for (const text of [
      "Product docs of the platform team",
      "https://mcp.example.com/mcp",
      "Server: Wiki MCP Server · version 1.4.0",
      "Teams: Payments",
      "get_page",
      "https://docs.example.com/pages/{id}",
      "https://docs.example.com/p/{id}/**",
      "Last 7 days: 120 read, 30 failed · last error: no answer in 30 seconds",
    ]) {
      expect(within(wiki).getByText(text)).toBeInTheDocument();
    }
    const tracker = await source("Issue tracker");
    expect(within(tracker).getByText("Last 7 days: no docs read")).toBeInTheDocument();
    expect(tracker).not.toHaveTextContent("last error");
    expect(tracker).not.toHaveTextContent("Server:");
    expect(within(tracker).getByText("No team uses it yet.")).toBeInTheDocument();
    expect(tracker).toHaveTextContent("Nothing is read until it is typed again.");
    expect(wiki).not.toHaveTextContent("Nothing is read until it is typed again.");
    for (const name of ["Edit Team wiki", "Remove Team wiki", "Add source"]) {
      expect(screen.getByRole("button", { name })).toBeInTheDocument();
    }
    expect(screen.queryByRole("heading", { name: "From global settings" })).not.toBeInTheDocument();
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("shows a viewer of a team both lists, with no address and no buttons", async () => {
    fakeApi({ "GET /api/teams/2/knowledge": { body: knowledgeTeamViewer } });
    const { container } = renderPart(<KnowledgeSources scope={{ team: 2 }} />, viewer);
    await source("Team wiki");
    expect(screen.getByText(line)).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Team sources" })).getByRole("group", { name: "Issue tracker" })).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "From global settings" })).getByRole("group", { name: "Team wiki" })).toBeInTheDocument();
    expect(container).not.toHaveTextContent("mcp.example.com");
    expect(container).not.toHaveTextContent("tracker.example.com/mcp");
    expect(container).not.toHaveTextContent("Teams:");
    expect(container).not.toHaveTextContent("No team uses it yet.");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("gives a maintainer buttons for the team's own sources only, and Remove asks first", async () => {
    let removed = false;
    const fake = fakeApi({
      "GET /api/teams/2/knowledge": () => ({ body: removed ? { ...knowledgeTeam, sources: [] } : knowledgeTeam }),
      "DELETE /api/teams/2/knowledge/src-tracker": () => {
        removed = true;
        return { status: 204 };
      },
    });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    const own = await source("Issue tracker");
    expect(within(await source("Team wiki")).queryByRole("button")).not.toBeInTheDocument();
    expect(within(await source("Team wiki")).getByText("Global")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add team source" })).toBeInTheDocument();

    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    fireEvent.click(within(own).getByRole("button", { name: "Remove Issue tracker" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("Remove Issue tracker?"));
    expect(fake.calls.filter((c) => c.method === "DELETE")).toHaveLength(0);

    confirm.mockReturnValue(true);
    fireEvent.click(within(own).getByRole("button", { name: "Remove Issue tracker" }));
    expect(await screen.findByText("No sources yet.")).toBeInTheDocument();
  });

  it("opens the form for a new and for a saved source, and Cancel closes it", async () => {
    fakeApi({ "GET /api/teams/2/knowledge": { body: knowledgeTeam } });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    fireEvent.click(await screen.findByRole("button", { name: "Add team source" }));
    const add = screen.getByRole("form", { name: "Add team source" });
    expect(screen.queryByRole("button", { name: "Add team source" })).not.toBeInTheDocument();
    fireEvent.click(within(add).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("form")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Edit Issue tracker" }));
    const edit = screen.getByRole("form", { name: "Edit Issue tracker" });
    expect(within(edit).getByLabelText("MCP server URL")).toHaveValue("https://tracker.example.com/mcp");
    fireEvent.click(within(edit).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("group", { name: "Issue tracker" })).toBeInTheDocument();
  });
});
