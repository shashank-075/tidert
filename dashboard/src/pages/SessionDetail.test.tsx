import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import SessionDetail from "./SessionDetail";
import SessionsList from "./SessionsList";
import type { SessionAnalysis, UsageEvent } from "@/lib/api/usage";

const T1 = "a".repeat(32), T2 = "b".repeat(32);
const event = (id: string, role: string, ts: string, input: number, cost: number): UsageEvent => ({
  id, ts, user_id: "u1", app_id: "support", agent_id: "assistant", run_id: null, session_id: "s1", provider: "anthropic", model: "anthropic/claude-sonnet-5.5",
  served_by: "anthropic", kind: "chat", prompt_tokens: input, completion_tokens: 400, cost_usd: cost, latency_ms: 1200, error_class: null, attempts: 1,
  failover_trail: null, truncated_dropped: 0, cache_hit: false, cache_read_tokens: input * 0.8, cache_write_tokens: 0, agent_role: role, trace_id: role === "worker" ? T1 : null,
});
const analysis: SessionAnalysis = {
  cost_usd: 4.48, window_tokens: 256000, peak_prompt_tokens: 155301,
  by_role: [
    { role: "worker", background: false, calls: 56, cost_usd: 2.56, prompt_tokens: 3829027, cache_read_tokens: 3097813, cache_write_tokens: 573024, completion_tokens: 25917 },
    { role: "compaction", background: true, calls: 16, cost_usd: 1.92, prompt_tokens: 438990, cache_read_tokens: 14040, cache_write_tokens: 936, completion_tokens: 89533 },
  ],
  turns: [
    { trace_id: T1, start: "2026-12-12T15:13:43Z", end: "2026-12-12T15:14:03Z", calls: 2, background_calls: 1, cost_usd: 0.07, background_cost_usd: 0.01, peak_prompt_tokens: 43500 },
    { trace_id: T2, start: "2026-12-12T15:15:34Z", end: "2026-12-12T15:16:16Z", calls: 8, background_calls: 1, cost_usd: 0.9, background_cost_usd: 0.08, peak_prompt_tokens: 155301 },
  ],
  signals: [
    { kind: "background_cost", severity: "high", values: { cost_usd: 1.92, share: 0.43, calls: 16, turns: 14, peak_prompt_tokens: 155301, window_tokens: 256000, peak_share: 0.61 } },
    { kind: "background_cache_low", severity: "high", values: { cache_ratio: 0.03, prompt_tokens: 438990 } },
    { kind: "heaviest_turn", severity: "info", values: { index: 2, trace_id: T2, cost_usd: 0.98, calls: 8, peak_prompt_tokens: 155301 } },
    { kind: "cache_working", severity: "good", values: { cache_ratio: 0.81, calls: 56 } },
  ],
};
const data = {
  session_id: "s1",
  events: [event("1", "worker", "2026-12-12T15:13:50Z", 43500, 0.07), event("2", "compaction", "2026-12-12T15:14:05Z", 7600, 0.01), event("3", "worker", "2026-12-12T15:16:10Z", 155301, 0.2)],
  summary: { total_requests: 3, total_tokens: 1, total_cost_usd: 4.48 },
  truncated: false,
  analysis,
};
const current = { data };
const added: unknown[] = [];
vi.mock("@/lib/api/experiments", () => ({
  useExperiments: () => ({ data: { experiments: [{ experiment: "memory-tree" }] } }),
  useAddToExperiment: () => ({ mutate: (v: unknown) => added.push(v), reset: () => {}, isPending: false, isError: false, isSuccess: added.length > 0 }),
}));
const pageArgs: Record<string, unknown>[] = [];
vi.mock("@/lib/api/traces", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/traces")>()),
  useTrace: (id: string) => ({
    isLoading: false,
    data: {
      trace_id: id,
      truncated: false,
      spans: [
        { trace_id: id, span_id: "turn" + id.slice(0, 4), service: "tide", name: "agent turn", start_ns: 0, end_ns: 9e9, status_code: 0, is_error: false, cost_usd: 0, attributes: { "tide.agent_id": "assistant", "tide.turn_id": "t" } },
        { trace_id: id, span_id: "aaaaaaaaaaaaaaa1", parent_span_id: "turn" + id.slice(0, 4), service: "gateway", name: "chat m", start_ns: 1e9, end_ns: 2e9, status_code: 0, is_error: false, cost_usd: 0.01, attributes: { "gen_ai.request.model": "m" } },
      ],
    },
  }),
  useCallContent: () => ({ isLoading: false, error: null, data: { input: JSON.stringify({ messages: [{ role: "user", content: "Confirm the Lyon date" }] }), output: JSON.stringify([{ message: { role: "assistant", content: "Done, the draft is ready." } }]), input_bytes: 1, output_bytes: 1, truncated: false } }),
}));
vi.mock("@/lib/api/auth", async (orig) => ({ ...(await orig<typeof import("@/lib/api/auth")>()), useUserDirectory: () => ({ data: new Map([["u1", { id: "u1", email: "ada@example.com", display_name: null }]]) }) }));
vi.mock("@/lib/api/usage", async (orig) => ({ ...(await orig<typeof import("@/lib/api/usage")>()), useUsageByApp: () => ({ data: { apps: [{ app_id: "support" }, { app_id: "billing" }] } }), useSessionsPage: (f: Record<string, unknown>) => { pageArgs.push(f); return { isLoading: false, isFetching: false, error: null, data: { sessions: [{ session_id: "s1", user_id: "u1", app_id: "support", first_seen_at: null, last_seen_at: null, events: 3, prompt_tokens: 10, completion_tokens: 5, cost_usd: 0.2, distinct_agents: 3, errors: 0, cache_hits: 0, failovers: 0 }], has_more: true, offset: 0 } }; }, useUsageSession: () => ({ isLoading: false, error: null, data: current.data }) }));

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {};
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
});

describe("Session detail", () => {
  it("explains where the money went, what it would cost without the unused summaries, and links each message to its trace", () => {
    render(
      <MemoryRouter initialEntries={["/sessions/s1"]}>
        <Routes><Route path="/sessions/:sessionId" element={<SessionDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(screen.getByText("Why this session cost $4.48")).toBeInTheDocument();
    expect(screen.getAllByText("43%").length).toBeGreaterThan(0);
    expect(screen.getByText(/Background calls cost \$1.92, 43% of the session/)).toBeInTheDocument();
    expect(screen.getByText(/barely use the cache \(3%\)/)).toBeInTheDocument();
    expect(screen.getAllByText("$2.56")).toHaveLength(2);
    expect(screen.getByText(/If summaries were prepared only when needed/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /open its trace/ })).toHaveAttribute("href", `/traces/${T2}`);
    expect(screen.getByRole("link", { name: /Message 1/ })).toHaveAttribute("href", `/traces/${T1}`);
    expect(screen.getByRole("img", { name: /Tokens sent on each model call/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /ada@example.com/ })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Their traces" })).toHaveAttribute("href", "/traces?user_id=u1");
    expect(screen.getByText("Every model call")).toBeInTheDocument();
  });

  it("marks a call whose tokens are not measured, and one the gateway counted", () => {
    current.data = { ...data, events: [{ ...data.events[0], usage_source: "counted" }, { ...data.events[2], usage_source: "estimate" }] };
    render(
      <MemoryRouter initialEntries={["/sessions/s1"]}>
        <Routes><Route path="/sessions/:sessionId" element={<SessionDetail />} /></Routes>
      </MemoryRouter>,
    );
    const marks = screen.getAllByText("not measured");
    expect(marks).toHaveLength(1);
    expect(marks[0]).toHaveAttribute("title", expect.stringContaining("The provider sent no usage"));
    expect(screen.getAllByText("counted by the gateway")).toHaveLength(1);
    current.data = data;
  });

  it("marks the compactions on the context and on their message, and explains one that freed nothing", () => {
    current.data = {
      ...data,
      analysis: {
        ...analysis,
        runtime_events: [
          { name: "context measured", at: "2026-12-12T15:15:40Z", trace_id: T2, values: { "context.tokens": 240000 } },
          { name: "context compacted", at: "2026-12-12T15:15:50Z", trace_id: T2, values: { "compact.tokens_freed": 0, "compact.tokens_before": 240000 } },
          { name: "context measured", at: "2026-12-12T15:16:00Z", trace_id: T2, values: { "context.tokens": 241000 } },
        ],
        signals: [{ kind: "compaction_freed_nothing", severity: "bad", values: { count: 1, compactions: 1 } }, ...analysis.signals],
      },
    };
    render(
      <MemoryRouter initialEntries={["/sessions/s1"]}>
        <Routes><Route path="/sessions/:sessionId" element={<SessionDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(screen.getByText("1 compaction freed nothing")).toBeInTheDocument();
    expect(screen.getByText("Counted by the runtime")).toBeInTheDocument();
    expect(screen.getByText("Compaction freed nothing")).toBeInTheDocument();
    expect(screen.getByTitle("1 compaction(s), 1 freed nothing")).toBeInTheDocument();
    current.data = data;
  });

  it("shows the conversation itself, what the user wrote and what the agent answered", () => {
    render(
      <MemoryRouter initialEntries={["/sessions/s1"]}>
        <Routes><Route path="/sessions/:sessionId" element={<SessionDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByText("Show the conversation"));
    expect(screen.getAllByText("Confirm the Lyon date").length).toBe(2);
    expect(screen.getAllByText("Done, the draft is ready.").length).toBe(2);
    expect(screen.getAllByRole("link", { name: "Open its trace" })[0]).toHaveAttribute("href", `/traces/${T1}`);
  });
});

describe("Sessions paging and sorting", () => {
  it("asks the gateway for the most expensive conversations and for the next page, past any first 200", () => {
    pageArgs.length = 0;
    render(<MemoryRouter initialEntries={["/sessions"]}><SessionsList /></MemoryRouter>);
    expect(screen.getByRole("link", { name: /s1/ })).toHaveAttribute("href", "/sessions/s1");
    fireEvent.click(screen.getByRole("button", { name: /^Cost/ }));
    expect(pageArgs.at(-1)).toMatchObject({ sort: { key: "cost", dir: "desc" }, offset: 0 });
    fireEvent.click(screen.getByText("Next →"));
    expect(pageArgs.at(-1)).toMatchObject({ sort: { key: "cost", dir: "desc" }, offset: 50 });
  });
});

describe("Sessions paging and sorting", () => {
  it("asks the gateway for the most expensive conversations and for the next page, past any first 200", () => {
    pageArgs.length = 0;
    render(<MemoryRouter initialEntries={["/sessions"]}><SessionsList /></MemoryRouter>);
    expect(screen.getByRole("link", { name: /s1/ })).toHaveAttribute("href", "/sessions/s1");
    fireEvent.click(screen.getByRole("button", { name: /^Cost/ }));
    expect(pageArgs.at(-1)).toMatchObject({ sort: { key: "cost", dir: "desc" }, offset: 0 });
    fireEvent.click(screen.getByText("Next →"));
    expect(pageArgs.at(-1)).toMatchObject({ sort: { key: "cost", dir: "desc" }, offset: 50 });
  });
});

describe("Sessions", () => {
  it("filters by user and app with pickers, and by errors with a toggle", () => {
    render(<MemoryRouter initialEntries={["/sessions"]}><SessionsList /></MemoryRouter>);
    expect(screen.queryByPlaceholderText(/user_id|app_id/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("combobox", { name: "user" }));
    expect(screen.getAllByText("ada@example.com").length).toBeGreaterThan(0);
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    fireEvent.click(screen.getByRole("combobox", { name: "app" }));
    expect(screen.getByText("billing")).toBeInTheDocument();
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    expect(screen.getByRole("button", { name: /With errors/ })).toHaveAttribute("aria-pressed", "false");
  });
});

describe("Adding a conversation to an experiment", () => {
  it("sends the experiment, the variant and the conversation it replays", () => {
    render(
      <MemoryRouter initialEntries={["/sessions/s1"]}>
        <Routes><Route path="/sessions/:sessionId" element={<SessionDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: /Add to an experiment/ }));
    fireEvent.change(screen.getByLabelText("Experiment"), { target: { value: "memory-tree" } });
    fireEvent.change(screen.getByLabelText("Variant"), { target: { value: "tree-on" } });
    fireEvent.change(screen.getByLabelText("Replay of (optional)"), { target: { value: "ada-prod" } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    expect(added).toEqual([{ experiment: "memory-tree", session_id: "s1", variant: "tree-on", source_session_id: "ada-prod" }]);
  });
});

