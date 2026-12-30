import { screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { ChainView, TeamModelsView } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  chainGlobal,
  chainRepoInherit,
  chainTeam,
  commentFooter,
  defaults,
  entrySonnet,
  knowledgeGlobal,
  librarySkills,
  maintainer,
  models,
  myTeams,
  repoDetail,
  repoKnowledge,
  repoPayments,
  repoTeams,
  reviewersNone,
  ruleSets,
  securitySettings,
  ssoAdmin,
  substrateOff,
  teamLimitsPayments,
  teamModelsPayments,
  teamPagePayments,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

const payments = "/api/repositories/main/acme/payments";

// The 3 settings pages, each with its usual API mocks, and what to wait for
// before the page counts as loaded.
const pages = [
  {
    name: "global settings",
    path: "/admin/settings",
    routes: () => ({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/admin/defaults": { body: defaults },
      "GET /api/admin/comment-footer": { body: commentFooter },
      "GET /api/admin/security-scans": { body: { enabled: true, maxRunning: 1, maxRunningSet: false, configMaxRunning: 1 } },
      "GET /api/admin/substrate": { body: substrateOff },
      "GET /api/skills": { body: librarySkills },
      "GET /api/rule-sets": { body: ruleSets },
      "GET /api/admin/models": { body: models },
      "GET /api/admin/chain": { body: { ...chainGlobal, entries: [entrySonnet] } },
      "GET /api/admin/security/chain": { body: { ...chainGlobal, source: "chain", entries: [entrySonnet] } },
      "GET /api/admin/knowledge": { body: knowledgeGlobal },
    }),
    ready: () => screen.findByRole("heading", { name: "Global settings", level: 1 }),
  },
  {
    name: "team models",
    path: "/teams/2?tab=models",
    routes: () => {
      const teamModels: TeamModelsView = teamModelsPayments;
      const chain: ChainView = chainTeam;
      return {
        "GET /api/me": { body: maintainer },
        "GET /api/me/teams": { body: myTeams },
        "GET /api/teams/2": { body: { ...teamPagePayments, role: teamModels.role } },
        "GET /api/teams/2/models": { body: teamModels },
        "GET /api/teams/2/chain": { body: chain },
        "GET /api/teams/2/security/chain": { body: { ...chainTeam, source: "chain" } },
        "GET /api/teams/2/limits": { body: teamLimitsPayments },
      };
    },
    ready: () => screen.findByRole("region", { name: "Review models" }),
  },
  {
    name: "repository settings",
    path: "/repos/main/acme/payments?tab=settings",
    routes: () => ({
      "GET /api/me": { body: ssoAdmin },
      [`GET ${payments}`]: { body: repoDetail(repoPayments) },
      "GET /api/skills": { body: librarySkills },
      [`GET ${payments}/inputs`]: { body: { branch: "main", skills: [], detected: [], instructions: "" } },
      [`GET ${payments}/teams`]: { body: repoTeams },
      [`GET ${payments}/chain`]: { body: chainRepoInherit },
      [`GET ${payments}/reviewers`]: { body: reviewersNone },
      [`GET ${payments}/knowledge`]: { body: repoKnowledge },
      [`GET ${payments}/security/settings`]: { body: securitySettings },
      [`GET ${payments}/security/chain`]: { body: { ...chainRepoInherit, source: "chain", team: "" } },
    }),
    ready: () => screen.findByRole("switch", { name: "Approve clean reviews" }),
  },
];

// open renders a page with every card open and waits until its data is in.
async function open(p: (typeof pages)[number]) {
  fakeApi(p.routes());
  renderApp(p.path, { unfolded: true });
  await p.ready();
  await waitFor(() => expect(screen.queryByText("Loading…")).not.toBeInTheDocument());
  await waitFor(() => expect(document.querySelectorAll(".badge.source").length).toBeGreaterThan(0));
}

// The one card order of the 3 pages. A page shows the cards of its level, so
// its labels must be a subsequence of this.
const order = [
  "Reviews",
  "CI jobs",
  "Linked repositories",
  "Comment layout",
  "Skills",
  "Rule sets",
  "Built-in rules",
  "Skills in the repository",
  "Review Job",
  "Comment footer",
  "Model list",
  "Review models",
  "Knowledge base",
  "Security scan",
  "Substrate",
  "Teams",
  "Remove repository",
];

// subsequence says whether every item of small is in big, in the same order.
function subsequence(small: string[], big: string[]) {
  let at = 0;
  for (const s of small) {
    at = big.indexOf(s, at);
    if (at < 0) return false;
    at++;
  }
  return true;
}

// A value from the global level is the normal case and has no badge, so
// "global" is not one of the words.
const sourceWords = /^(custom|config file|team .+|same as review models)$/;

describe.each(pages)("settings words: $name", (p) => {
  it("no text or aria-label says chain", async () => {
    await open(p);
    const word = /\bchains?\b/i;
    expect(document.body.textContent ?? "").not.toMatch(word);
    const labels = [...document.querySelectorAll("[aria-label]")].map((e) => e.getAttribute("aria-label") ?? "");
    expect(labels.filter((l) => word.test(l))).toEqual([]);
  });

  it("source badges use the 4 words only", async () => {
    await open(p);
    const words = [...document.querySelectorAll(".badge.source")].map((b) => (b.textContent ?? "").trim());
    expect(words.filter((w) => !sourceWords.test(w))).toEqual([]);
    // A badge in a row name or a card title says where a value comes from.
    const others = [...document.querySelectorAll(".set .name .badge, button[data-fold] .badge")].filter((b) => !b.classList.contains("source"));
    expect(others.map((b) => b.textContent)).toEqual([]);
  });

  it("a card title is its name, with a badge at most: no summary after it", async () => {
    await open(p);
    const cards = [...document.querySelectorAll<HTMLElement>("[data-fold-card]")];
    expect(cards.length).toBeGreaterThan(0);
    for (const card of cards) {
      const head = card.querySelector<HTMLElement>(":scope > h2 [data-fold]");
      let text = head?.textContent ?? "";
      for (const b of head?.querySelectorAll(".badge") ?? []) text = text.replace(b.textContent ?? "", "");
      expect(text.trim()).toBe(card.getAttribute("aria-label"));
    }
  });

  it("the cards come in one order", async () => {
    await open(p);
    const labels = [...document.querySelectorAll("[data-fold-card]")].map((e) => e.getAttribute("aria-label") ?? "");
    expect(labels.length).toBeGreaterThan(0);
    expect(subsequence(labels, order), labels.join(" > ")).toBe(true);
  });
});
