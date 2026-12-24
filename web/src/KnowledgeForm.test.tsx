import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { KnowledgeConnectView, KnowledgeSourceView } from "./api";
import { KnowledgeForm } from "./KnowledgeForm";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeConnect, sourceTracker, sourceWiki, teamEmpty, teamPayments } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const secret = "Bearer secret-token-1234";
const type = (label: string | RegExp, value: string, within_?: HTMLElement) =>
  fireEvent.change((within_ ? within(within_) : screen).getByLabelText(label), { target: { value } });
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const tool = (name: string) => screen.getByRole("group", { name });
const offer = (name: string) => screen.getByRole("checkbox", { name: `Offer ${name}` });
const newURLText = "Type the header value again to use a new URL.";

describe("KnowledgeForm, a new global source", () => {
  it("connects, offers tools with what the server says, and saves the form", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const fake = fakeApi({
      "GET /api/teams": { body: [teamPayments, teamEmpty] },
      "POST /api/admin/knowledge/connect": () => new Promise<Reply>((r) => (answer = r)),
      "POST /api/admin/knowledge": { status: 201, body: sourceWiki },
    });
    const done = vi.fn();
    const { container, client, rerender } = renderPart(<KnowledgeForm scope="global" onClose={done} />);

    expect(screen.getByLabelText("Header name")).toHaveValue("Authorization");
    const value = screen.getByLabelText("Header value");
    expect(value).toHaveAttribute("type", "password");
    expect(value).toHaveAttribute("autocomplete", "new-password");
    expect(value).toHaveAttribute("data-1p-ignore");
    expect(screen.queryByLabelText("Filter tools")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Test" })).not.toBeInTheDocument();

    type("Name", " Team wiki ");
    type("MCP server URL", " https://mcp.example.com/mcp ");
    type("Header value", secret);
    click("Connect and list tools");
    expect(await screen.findByRole("button", { name: "Connecting…" })).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("This can take up to 45 seconds.");
    await vi.waitFor(() => expect(fake.find("POST", "/api/admin/knowledge/connect")).toHaveLength(1));
    expect(fake.find("POST", "/api/admin/knowledge/connect")[0].body).toEqual({
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
    });
    answer({ body: knowledgeConnect });

    const about = await screen.findByRole("region", { name: "About this server" });
    expect(about).toHaveTextContent("Wiki MCP Server");
    expect(about).toHaveTextContent("version 1.4.0");
    expect(about).toHaveTextContent("<b>Not bold</b>");
    expect(about).toHaveTextContent("The server wrote this text. The review model never sees it.");
    expect(container.querySelector("a")).toBeNull();
    expect(screen.getByText("3 tools · 2 can be offered")).toBeInTheDocument();

    expect(tool("get_page")).toHaveTextContent("read-only");
    expect(tool("get_page")).toHaveTextContent("Get one page as markdown.");
    expect(tool("get_page")).toHaveTextContent("inputs: pageId (string, required), format (string)");
    expect(tool("read_ticket")).not.toHaveTextContent("read-only");
    expect(offer("delete_page")).toBeDisabled();
    expect(tool("delete_page")).toHaveTextContent("Can't be offered: this tool can change or delete data");
    expect(within(tool("get_page")).queryByLabelText("Reads links like")).not.toBeInTheDocument();

    // Enter in the filter does not submit the form.
    expect(fireEvent.keyDown(screen.getByLabelText("Filter tools"), { key: "Enter" })).toBe(false);
    type("Filter tools", "ticket");
    expect(screen.queryByRole("group", { name: "get_page" })).not.toBeInTheDocument();
    expect(tool("read_ticket")).toBeInTheDocument();
    type("Filter tools", "nothing");
    expect(screen.getByText("No tool matches.")).toBeInTheDocument();
    type("Filter tools", "");

    fireEvent.click(offer("get_page"));
    const page = tool("get_page");
    expect(page).toHaveTextContent("{name} takes one part of the path, * skips one, and ** at the end skips the rest.");
    expect(page).toHaveTextContent("{url} (the whole link), {name} (a part of the pattern), or a fixed value.");
    type("Reads links like", " https://docs.example.com/pages/{id} \n\nhttps://docs.example.com/p/{id}", page);
    type("pageId (string, required)", "{id}", page);
    expect(within(page).getByLabelText("format (string)")).toHaveValue("");
    expect(within(page).queryByRole("checkbox", { name: "I checked that this tool only reads" })).not.toBeInTheDocument();
    fireEvent.click(offer("read_ticket"));
    const ticket = tool("read_ticket");
    type("Reads links like", "https://tracker.example.com/issue/{key}", ticket);
    type("key (string, required)", "{key}", ticket);
    fireEvent.click(within(ticket).getByRole("checkbox", { name: "I checked that this tool only reads" }));

    type("Your description (shown to repositories)", "Product docs");
    const teams = screen.getByRole("group", { name: "Teams that may use it" });
    expect(teams).toHaveTextContent(
      "Every team you pick can read every doc this source's account can read. Use one source per team to keep teams apart.",
    );
    fireEvent.click(await within(teams).findByRole("checkbox", { name: "Platform" }));
    expect(container.querySelector("[style]")).toBeNull();

    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("POST", "/api/admin/knowledge")[0].body).toEqual({
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
      name: "Team wiki",
      description: "Product docs",
      tools: [
        {
          name: "get_page",
          patterns: ["https://docs.example.com/pages/{id}", "https://docs.example.com/p/{id}"],
          inputs: { pageId: "{id}" },
          checked: false,
        },
        { name: "read_ticket", patterns: ["https://tracker.example.com/issue/{key}"], inputs: { key: "{key}" }, checked: true },
      ],
      teams: [teamEmpty.id],
    });
    // The header value is in no query key, and in nothing once the form is gone.
    expect(JSON.stringify(client.getQueryCache().getAll().map((q) => q.queryKey))).not.toContain("secret-token");
    expect(client.getMutationCache().getAll().length).toBeGreaterThan(0);
    rerender(<></>);
    await vi.waitFor(() => expect(client.getMutationCache().getAll()).toHaveLength(0));
  });
});

const teamPath = "/api/teams/2/knowledge";
const edit = (source: KnowledgeSourceView = sourceTracker, done = () => undefined) =>
  renderPart(<KnowledgeForm scope={{ team: 2 }} source={source} onClose={done} />);

describe("KnowledgeForm, a saved source", () => {
  it("shows the saved tools without Connect, and posts nothing for a new URL with no value", async () => {
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: knowledgeConnect }, [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    edit(sourceTracker, done);
    expect(screen.getByLabelText("Name")).toHaveValue("Issue tracker");
    expect(screen.getByLabelText("Header value")).toHaveValue("");
    expect(offer("get_issue")).toBeChecked();
    expect(within(tool("get_issue")).getByLabelText("Reads links like")).toHaveValue("https://tracker.example.com/issue/{key}");
    expect(within(tool("get_issue")).getByLabelText("key")).toHaveValue("{key}");
    expect(within(tool("get_issue")).getByRole("checkbox", { name: "I checked that this tool only reads" })).toBeChecked();
    expect(screen.queryByRole("group", { name: "Teams that may use it" })).not.toBeInTheDocument();
    expect(screen.queryByText(/Every team you pick/)).not.toBeInTheDocument();
    expect(screen.queryByText("Type the header value again.")).not.toBeInTheDocument();

    type("MCP server URL", "https://other.example.com/mcp");
    for (const button of ["Connect and list tools", "Test", "Save"]) {
      click(button);
      expect(screen.getAllByText(newURLText).length).toBeGreaterThan(0);
    }
    expect(screen.getAllByText(newURLText)).toHaveLength(3);
    expect(fake.calls).toHaveLength(0);

    // A typed value takes the messages away, and goes with the id.
    type("Header value", secret);
    expect(screen.queryByText(newURLText)).not.toBeInTheDocument();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("PUT", `${teamPath}/src-tracker`)[0].body).toEqual({
      id: "src-tracker",
      url: "https://other.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
      name: "Issue tracker",
      description: "",
      tools: [{ name: "get_issue", patterns: ["https://tracker.example.com/issue/{key}"], inputs: { key: "{key}" }, checked: false }],
      teams: [],
    });
  });

  it("uses the stored value at the stored URL, and shows a refusal near its button", async () => {
    const fake = fakeApi({
      [`POST ${teamPath}/test`]: { status: 400, body: { error: "this server answers without a token; make it require one" } },
      [`PUT ${teamPath}/src-tracker`]: { status: 400, body: { error: 'tool "get_issue": add a link pattern' } },
    });
    edit();
    type("Test with a link", "https://tracker.example.com/issue/AB-1");
    click("Test");
    expect(await screen.findByText("this server answers without a token; make it require one")).toBeInTheDocument();
    expect(fake.find("POST", `${teamPath}/test`)[0].body).toMatchObject({
      id: "src-tracker",
      url: "https://tracker.example.com/mcp",
      headerValue: "",
      link: "https://tracker.example.com/issue/AB-1",
    });
    type("Reads links like", "", tool("get_issue"));
    click("Save");
    expect(await screen.findByText('tool "get_issue": add a link pattern')).toBeInTheDocument();
    expect(screen.getByRole("form", { name: "Edit Issue tracker" })).toBeInTheDocument();
  });

  it("says to type a broken header value again", () => {
    edit({ ...sourceTracker, headerBroken: true });
    expect(screen.getByText("Type the header value again.")).toBeInTheDocument();
    type("Header value", secret);
    expect(screen.queryByText("Type the header value again.")).not.toBeInTheDocument();
  });

  it("keeps what was filled in over a Connect, and keeps a tool the server lost until it is unticked", async () => {
    // A tool that is named like a field of every object, and 2 tools whose
    // names were cut to the same one.
    const cut = { name: "long…", description: "", readOnly: true, problem: "this tool's name has more than 200 characters", inputs: [] };
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [
        { ...knowledgeConnect.tools[0], name: "constructor", inputs: [{ name: "toString", type: "string", description: "", required: false }] },
        cut,
        cut,
        knowledgeConnect.tools[1],
      ],
    };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: listed }, [`PUT ${teamPath}/src-wiki`]: { body: sourceWiki } });
    const errors = vi.spyOn(console, "error");
    const done = vi.fn();
    edit({ ...sourceWiki, teams: [] }, done);
    type("Reads links like", "https://docs.example.com/new/{id}", tool("get_page"));
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(fake.find("POST", `${teamPath}/connect`)[0].body).toEqual({
      id: "src-wiki",
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: "",
    });

    const gone = tool("get_page");
    expect(gone).toHaveTextContent("The server no longer has this tool. Untick it to save.");
    expect(offer("get_page")).toBeChecked();
    expect(offer("get_page")).toBeEnabled();
    expect(screen.getAllByRole("group", { name: "long…" })).toHaveLength(2);
    fireEvent.click(offer("constructor"));
    expect(within(tool("constructor")).getByLabelText("toString (string)")).toHaveValue("");
    expect(errors).not.toHaveBeenCalled();
    type("Reads links like", "https://docs.example.com/c/{id}", tool("constructor"));

    // A second Connect keeps what was typed.
    click("Connect and list tools");
    await vi.waitFor(() => expect(fake.find("POST", `${teamPath}/connect`)).toHaveLength(2));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Connect and list tools" })).toBeEnabled());
    expect(within(tool("constructor")).getByLabelText("Reads links like")).toHaveValue("https://docs.example.com/c/{id}");

    fireEvent.click(offer("get_page"));
    expect(offer("get_page")).not.toBeChecked();
    expect(offer("get_page")).toBeDisabled();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("PUT", `${teamPath}/src-wiki`)[0].body).toMatchObject({
      tools: [{ name: "constructor", patterns: ["https://docs.example.com/c/{id}"], inputs: {}, checked: false }],
    });
  });

  it("can untick a saved tool that has a problem now", async () => {
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [{ ...knowledgeConnect.tools[2], name: "get_issue" }],
    };
    fakeApi({ [`POST ${teamPath}/connect`]: { body: listed } });
    edit();
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(tool("get_issue")).toHaveTextContent("Can't be offered: this tool can change or delete data");
    expect(offer("get_issue")).toBeEnabled();
    fireEvent.click(offer("get_issue"));
    expect(offer("get_issue")).toBeDisabled();
  });
});

const movedText = "The address changed. Connect again to see the tools of this server.";
const addressA = "https://a.example.com/mcp";
const addressB = "https://b.example.com/mcp";
const tick = () => within(tool("get_issue")).getByRole("checkbox", { name: "I checked that this tool only reads" });

// noAnswer says that the page shows nothing of what a server answered.
function noAnswer() {
  expect(screen.queryByRole("region", { name: "About this server" })).not.toBeInTheDocument();
  expect(screen.queryByText("3 tools · 2 can be offered")).not.toBeInTheDocument();
  expect(screen.queryByRole("group", { name: "read_ticket" })).not.toBeInTheDocument();
}

describe("KnowledgeForm, the answer of a Connect belongs to its address", () => {
  it("counts only at that address, and a failed Connect takes it away", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const path = `${teamPath}/connect`;
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>((r) => (answer = r)) });
    renderPart(<KnowledgeForm scope={{ team: 2 }} onClose={() => undefined} />);
    const connect = async (times: number, reply: Reply) => {
      click("Connect and list tools");
      await vi.waitFor(() => expect(fake.find("POST", path)).toHaveLength(times));
      return () => answer(reply);
    };
    type("MCP server URL", addressA);
    type("Header value", secret);

    // The address changes while the server of A has not answered yet.
    const late = await connect(1, { body: knowledgeConnect });
    type("MCP server URL", addressB);
    late();
    expect(await screen.findByText(movedText)).toBeInTheDocument();
    noAnswer();
    expect(screen.getByLabelText("Your description (shown to repositories)")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();

    type("MCP server URL", ` ${addressA} `);
    expect(screen.getByRole("region", { name: "About this server" })).toBeInTheDocument();
    expect(screen.getByText("3 tools · 2 can be offered")).toBeInTheDocument();
    expect(screen.queryByText(movedText)).not.toBeInTheDocument();

    // After a change of address only the picked tools stay, with what was typed.
    fireEvent.click(offer("get_page"));
    type("Reads links like", "https://docs.example.com/pages/{id}", tool("get_page"));
    type("pageId (string, required)", "{id}", tool("get_page"));
    type("MCP server URL", addressB);
    noAnswer();
    expect(screen.getByText(movedText)).toBeInTheDocument();
    expect(within(tool("get_page")).getByLabelText("Reads links like")).toHaveValue("https://docs.example.com/pages/{id}");
    expect(within(tool("get_page")).getByLabelText("pageId")).toHaveValue("{id}");
    type("MCP server URL", addressA);
    expect(tool("read_ticket")).toBeInTheDocument();

    const failed = await connect(2, { status: 400, body: { error: "no MCP server answered at this address" } });
    failed();
    expect(await screen.findByText("no MCP server answered at this address")).toBeInTheDocument();
    noAnswer();
    expect(screen.queryByText(movedText)).not.toBeInTheDocument();
    expect(tool("get_page")).toBeInTheDocument();
    expect(screen.getByLabelText("Your description (shown to repositories)")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
  });

  it("sends a read-only tick only to the address where it was made", async () => {
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [{ name: "get_issue", description: "", readOnly: false, problem: "", inputs: [] }],
    };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: listed }, [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    edit(sourceTracker, done);
    let saves = 0;
    const sent = async () => {
      click("Save");
      saves++;
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(saves));
      return (fake.find("PUT", `${teamPath}/src-tracker`)[saves - 1].body as { tools: { checked: boolean }[] }).tools[0].checked;
    };
    // The stored tick is for the stored address.
    type("Header value", secret);
    type("MCP server URL", addressB);
    expect(tick()).not.toBeChecked();
    expect(await sent()).toBe(false);
    type("MCP server URL", sourceTracker.url);
    expect(tick()).toBeChecked();
    expect(await sent()).toBe(true);

    // A tick made with the tools of B in view is for B.
    type("MCP server URL", addressB);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(tick()).not.toBeChecked();
    fireEvent.click(tick());
    expect(await sent()).toBe(true);
    type("MCP server URL", "https://c.example.com/mcp");
    expect(tick()).not.toBeChecked();
    expect(await sent()).toBe(false);
  });
});

const twoTools: KnowledgeSourceView = {
  ...sourceTracker,
  tools: [
    { ...sourceTracker.tools[0], name: "b_tool", patterns: ["https://tracker.example.com/b/{key}"], inputs: { key: "{key}", lost: "x" } },
    { ...sourceTracker.tools[0], name: "a_tool", patterns: ["https://tracker.example.com/a/{key}"] },
  ],
};
const sentTools = (fake: ReturnType<typeof fakeApi>, at: number) =>
  (fake.find("PUT", `${teamPath}/src-tracker`)[at].body as { tools: { name: string; inputs: Record<string, string> }[] }).tools;

describe("KnowledgeForm, errors and ticks over a change", () => {
  it("shows the error of a Connect or a Save only for the address that was asked", async () => {
    fakeApi({
      [`POST ${teamPath}/connect`]: { status: 400, body: { error: "no MCP server answered at this address" } },
      [`PUT ${teamPath}/src-tracker`]: { status: 400, body: { error: "could not check that this server needs the header; try again" } },
    });
    edit();
    type("Header value", secret);
    for (const [button, text] of [
      ["Connect and list tools", "no MCP server answered at this address"],
      ["Save", "could not check that this server needs the header; try again"],
    ]) {
      type("MCP server URL", sourceTracker.url);
      click(button);
      expect(await screen.findByText(text)).toBeInTheDocument();
      type("MCP server URL", "https://other.example.com/mcp");
      expect(screen.queryByText(text)).not.toBeInTheDocument();
      // The text of the field is trimmed, as what is sent.
      type("MCP server URL", ` ${sourceTracker.url} `);
      expect(screen.getByText(text)).toBeInTheDocument();
    }
  });

  it("keeps the read-only tick box when the last tick is taken away before a Connect", async () => {
    let reply: Reply = { body: knowledgeConnect };
    fakeApi({ [`POST ${teamPath}/connect`]: () => reply });
    edit();
    type("Header value", secret);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    fireEvent.click(offer("read_ticket"));
    const box = () => within(tool("read_ticket")).getByRole("checkbox", { name: "I checked that this tool only reads" });
    fireEvent.click(box());

    reply = { status: 400, body: { error: "no MCP server answered at this address" } };
    click("Connect and list tools");
    await screen.findByText("no MCP server answered at this address");
    expect(box()).toBeChecked();
    fireEvent.click(box());
    expect(box()).not.toBeChecked();
    fireEvent.click(box());
    expect(box()).toBeChecked();
  });
});

describe("KnowledgeForm, what a Save sends of the tools", () => {
  it("sends no tool without a row, also when another person removed it", async () => {
    const fake = fakeApi({ [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    const { rerender } = edit(twoTools, done);
    // The list was read again: the other person's save has no b_tool.
    rerender(<KnowledgeForm scope={{ team: 2 }} source={{ ...twoTools, tools: [twoTools.tools[1]] }} onClose={done} />);
    expect(offer("b_tool")).toBeChecked();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(1));
    expect(sentTools(fake, 0).map((t) => t.name)).toEqual(["b_tool", "a_tool"]);
    fireEvent.click(offer("b_tool"));
    expect(offer("b_tool")).not.toBeChecked();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(2));
    expect(sentTools(fake, 1).map((t) => t.name)).toEqual(["a_tool"]);
  });

  it("sends the saved tools first and in their order, without an input that the server lost", async () => {
    const tool_ = (name: string) => ({ name, description: "", readOnly: true, problem: "", inputs: [{ name: "key", type: "string", description: "", required: true }] });
    const listed: KnowledgeConnectView = { ...knowledgeConnect, tools: [tool_("new_tool"), tool_("a_tool"), tool_("b_tool")] };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: listed }, [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    edit(twoTools, done);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    fireEvent.click(offer("new_tool"));
    type("Reads links like", "https://tracker.example.com/new/{key}", tool("new_tool"));
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    const tools = sentTools(fake, 0);
    expect(tools.map((t) => t.name)).toEqual(["b_tool", "a_tool", "new_tool"]);
    expect(tools[0].inputs).toEqual({ key: "{key}" });
  });
});
