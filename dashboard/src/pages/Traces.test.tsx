import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import TracesList from "./TracesList";
import TraceDetail from "./TraceDetail";
import { GatewayApiError } from "@/lib/api/client";
import type { TraceSpan } from "@/lib/api/traces";

const T = "4bf92f3577b34da6a3ce929d0e0e4736";
const ms = (n: number) => 1_800_000_000_000_000_000 + n * 1e6;
const sp = (id: string, parent: string | undefined, name: string, a: number, b: number, extra: Partial<TraceSpan> = {}): TraceSpan => ({
  trace_id: T, span_id: id, parent_span_id: parent, service: "tide", name, start_ns: ms(a), end_ns: ms(b), status_code: 0, is_error: false, cost_usd: 0, attributes: {}, ...extra,
});
const spans: TraceSpan[] = [
  sp("root", undefined, "agent turn", 0, 9000, { session_id: "s1", app_id: "support", attributes: { "tide.agent_id": "assistant", "tide.turn_id": "t" } }),
  sp("m1", "root", "chat anthropic/claude-sonnet-5.5", 0, 2000, { service: "gateway", cost_usd: 0.13, attributes: { "gen_ai.request.model": "anthropic/claude-sonnet-5.5", "gen_ai.usage.input_tokens": 61000, "gen_ai.usage.output_tokens": 3400, "gateway.usage.cache_read_tokens": 27000, "gateway.served_by": "anthropic" } }),
  sp("spawn", "root", "tool agent_spawn.agent", 2100, 8000),
  sp("w", "root", "agent turn", 2110, 7000, { attributes: { "tide.agent_id": "mail_writer", "tide.turn_id": "t2" } }),
  sp("wd", "w", "tool mcp.gmail_create_draft", 3000, 3500, { is_error: true, status_message: "Write this mail in English" }),
];

const draftStats = { name: "mcp.gmail_create_draft", calls: 20, errors: 5, cost_usd: 0, avg_ms: 800, p50_ms: 700, p95_ms: 1500, max_ms: 2100, top_errors: [{ message: "Write this mail in English", count: 5, trace_id: T }] };
const state = {
  contents: {} as Record<string, unknown>,
  list: {} as Record<string, unknown>,
  detail: {} as Record<string, unknown>,
  lastFilters: undefined as unknown,
  content: {} as Record<string, unknown>,
  tools: {} as Record<string, unknown>,
  toolsAsked: [] as unknown[],
  stats: { isLoading: false, error: null, data: { hours: 168, spans: 40, complete: true, tools: [draftStats, { ...draftStats, name: "mcp.search_directory", errors: 0, top_errors: [] }], models: [{ ...draftStats, name: "anthropic/claude-sonnet-5.5", errors: 0, top_errors: [], cost_usd: 1.2 }] } } as Record<string, unknown>,
};
vi.mock("@/lib/api/usage", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/usage")>()),
  useUsageByApp: () => ({ data: { apps: [{ app_id: "support" }, { app_id: "billing" }] } }),
  useUsageSessionsList: () => ({
    data: {
      sessions: [
        { session_id: "s1-main-session", user_id: "u1", app_id: "support", last_seen_at: "2026-12-12T10:00:00Z", cost_usd: 1.5 },
        { session_id: "s1-main-session::agent::run1", user_id: "u1", app_id: "support", last_seen_at: "2026-12-12T10:00:00Z", cost_usd: 0.2 },
      ],
    },
  }),
}));
vi.mock("@/lib/api/auth", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/auth")>()),
  useUserDirectory: () => ({ data: new Map([["u1", { id: "u1", email: "ada@example.com", display_name: null }]]) }),
}));
vi.mock("@/lib/api/config", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/config")>()),
  useModels: () => ({ data: { rows: [{ alias: "anthropic/claude-sonnet-5.5", cost_per_1k_input_tokens: 0.002, cost_per_1k_output_tokens: 0.01, cost_per_1k_cache_read_tokens: 0.0001, cost_per_1k_cache_write_tokens: 0.0025, max_context_tokens: 200000 }] } }),
}));
const feedback = {
  added: [] as unknown[],
  reviewed: [] as unknown[],
  list: [] as unknown[],
  lastFilter: undefined as unknown,
};
const rating = { id: 7, trace_id: T, kind: "feedback", score: -1, comment: "It wrote to the wrong promoter", author: "app", user_id: "u1", session_id: "s1", app_id: "support", created_at: "2026-12-13T05:00:00Z" };
vi.mock("@/lib/api/feedback", () => ({
  useFeedbackSummary: () => ({ data: { summary: { positive: 3, negative: 2, notes: 1, to_review: 1, labels: { "wrong recipient": 2 }, per_day: {} } } }),
  useFeedbackList: (_h: number, f: unknown) => { feedback.lastFilter = f; return { isLoading: false, error: null, isFetching: false, data: { items: feedback.list } }; },
  useTraceFeedback: () => ({ isLoading: false, error: null, data: { items: [rating] } }),
  useAddNote: () => ({ mutate: (n: unknown) => feedback.added.push(n), isPending: false, error: null }),
  useReviewFeedback: () => ({ mutate: (r: unknown) => feedback.reviewed.push(r) }),
  useDeleteFeedback: () => ({ mutate: vi.fn() }),
}));
vi.mock("@/lib/api/traces", async (orig) => {
  const real = await orig<typeof import("@/lib/api/traces")>();
  return { ...real, useTraces: (f: unknown) => { state.lastFilters = f; return state.list; }, useTrace: () => state.detail, useTraceStats: () => state.stats, useTraceFailures: () => ({ data: { causes: [] } }), useToolInsights: (h: unknown, app?: string) => { (state.toolsAsked as unknown[]).push({ h, app }); return state.tools; }, useCallContent: (_t: string, span: string) => (state.contents as Record<string, unknown>)[span] ?? state.content };
});

beforeEach(() => {
  Object.defineProperty(window, "matchMedia", { writable: true, value: () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }) });
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView = () => {};
});

describe("Traces list", () => {
  it("tells how to turn traces on when the gateway does not store them", () => {
    state.list = { isLoading: false, error: new GatewayApiError(404, {}), data: undefined, refetch: vi.fn() };
    render(<MemoryRouter><TracesList /></MemoryRouter>);
    expect(screen.getByText(/not stored on this gateway/i)).toBeInTheDocument();
    expect(screen.getByText(/TIDE_GATEWAY_TRACES=true/)).toBeInTheDocument();
  });

  it("lists traces with their cost and links each to its waterfall and session", () => {
    state.list = {
      isLoading: false, error: null, isFetching: false, refetch: vi.fn(),
      data: { has_more: true, next_cursor: "1:abc", items: [{ trace_id: T, name: "agent turn", service: "tide", app_id: "support", session_id: "s1", start_ns: ms(0), end_ns: ms(9000), spans: 5, errors: 1, cost_usd: 0.131 }] },
    };
    render(<MemoryRouter><TracesList /></MemoryRouter>);
    expect(screen.getByRole("link", { name: "agent turn" })).toHaveAttribute("href", `/traces/${T}`);
    expect(screen.getByRole("link", { name: "s1" })).toHaveAttribute("href", "/sessions/s1");
    expect(screen.getByText("$0.13")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /next/ })).toBeEnabled();
    expect(screen.getByRole("button", { name: /previous/ })).toBeDisabled();
  });
});

describe("Trace detail", () => {
  it("draws the waterfall and opens a step's card with its cost, cache and error", () => {
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    const tree = screen.getByRole("tree", { name: "Trace steps" });
    expect(within(tree).getByText("assistant")).toBeInTheDocument();
    expect(within(tree).getByText("Delegate")).toBeInTheDocument();
    expect(within(tree).getByText("mail_writer")).toBeInTheDocument();
    expect(within(tree).getByText("ended on an error")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the session" })).toHaveAttribute("href", "/sessions/s1");

    fireEvent.click(within(tree).getByText("Model call").closest("[role=treeitem]")!);
    const card = screen.getByRole("dialog", { name: "Step Model call" });
    expect(within(card).getByText("$0.13")).toBeInTheDocument();
    expect(within(card).getByText(/44% read from cache/)).toBeInTheDocument();
    expect(within(card).getAllByText("anthropic").length).toBeGreaterThan(0);

    fireEvent.click(within(tree).getByText("gmail_create_draft").closest("[role=treeitem]")!);
    expect(within(screen.getByRole("dialog")).getByText("Write this mail in English")).toBeInTheDocument();
    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("filters to the errors and the path that leads to them", () => {
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Errors only" }));
    const tree = screen.getByRole("tree", { name: "Trace steps" });
    expect(within(tree).queryByText("Model call")).not.toBeInTheDocument();
    expect(within(tree).getByText("gmail_create_draft")).toBeInTheDocument();
  });
});

describe("Traces filters", () => {
  it("picks the app and the session from lists, not from typed ids", () => {
    state.list = { isLoading: false, error: null, isFetching: false, refetch: vi.fn(), data: { has_more: false, items: [] } };
    render(<MemoryRouter><TracesList /></MemoryRouter>);
    expect(screen.queryByPlaceholderText(/App id|Session id/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("combobox", { name: /app/i }));
    expect(screen.getByText("billing")).toBeInTheDocument();
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    fireEvent.click(screen.getByRole("combobox", { name: /session/i }));
    expect(screen.getByText(/ada@example.com · .* · \$1.50 · s1-main-/)).toBeInTheDocument();
    expect(screen.queryByText(/::agent::/)).not.toBeInTheDocument();
  });

  it("shows whose message each trace is, and narrows the list to one user", () => {
    let seen = "";
    const Probe = () => {
      seen = useLocation().search;
      return null;
    };
    state.list = {
      isLoading: false, error: null, isFetching: false, refetch: vi.fn(),
      data: { has_more: false, items: [{ trace_id: T, name: "agent turn", service: "tide", app_id: "support", session_id: "s1", user_id: "u1", start_ns: ms(0), end_ns: ms(9000), spans: 5, errors: 0, cost_usd: 0.1 }] },
    };
    render(<MemoryRouter><TracesList /><Probe /></MemoryRouter>);
    expect(screen.getByRole("columnheader", { name: "User" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "ada@example.com" }));
    expect(seen).toContain("user_id=u1");
    fireEvent.click(screen.getByRole("combobox", { name: /user/i }));
    expect(screen.getAllByText("ada@example.com").length).toBeGreaterThan(0);
  });
});

describe("Trace detail, what happened", () => {
  it("says in a sentence what failed, where the money and the context went, and opens the step", async () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    const said = screen.getByRole("list", { name: "What happened" });
    expect(within(said).getByText("1 failed · 1 agent stopped")).toBeInTheDocument();
    expect(within(said).getByTitle("1× gmail_create_draft: Write this mail in English")).toBeInTheDocument();
    expect(within(said).getByText("Cache 44% read")).toBeInTheDocument();
    expect(within(said).getByText("Context peak 61k · 31% of window")).toBeInTheDocument();

    fireEvent.click(within(said).getByText("Context peak 61k · 31% of window"));
    expect(await screen.findByRole("dialog", { name: "Step Model call" })).toBeInTheDocument();

    const analysis = screen.getByRole("tablist", { name: "Trace views" });
    fireEvent.mouseDown(within(analysis).getByRole("tab", { name: /Errors/ }));
    expect(screen.getAllByText("Write this mail in English").length).toBeGreaterThan(0);
  });

  it("opens the step named in the link", async () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}?step=wd`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(await screen.findByRole("dialog", { name: "Step gmail_create_draft" })).toBeInTheDocument();
  });
});

describe("What the agent saw", () => {
  it("shows a tool's arguments and result, and what changed between two calls", () => {
    const withCalls: TraceSpan[] = [
      ...spans.filter((x) => x.span_id !== "wd"),
      sp("w1", "w", "chat anthropic/claude-haiku-5.5", 2200, 2900, { service: "gateway", attributes: { "gen_ai.request.model": "haiku", "gen_ai.usage.input_tokens": 9000 } }),
      sp("wt", "w", "tool mcp.search_directory", 3000, 3400, { attributes: { "tide.tool.call_id": "c1", "tide.tool.name": "mcp.search_directory" } }),
      sp("w2", "w", "chat anthropic/claude-haiku-5.5", 3500, 4200, { service: "gateway", attributes: { "gen_ai.request.model": "haiku", "gen_ai.usage.input_tokens": 9400 } }),
    ];
    const ok = (input: unknown, output: unknown) => ({ isLoading: false, error: null, data: { input: JSON.stringify(input), output: JSON.stringify(output), input_bytes: 1, output_bytes: 1, truncated: false } });
    state.contents = {
      w1: ok({ messages: [{ role: "user", content: "Find Lyon promoters" }], tools: [{ type: "function", function: { name: "search_directory", description: "Find promoters by city", parameters: { type: "object", required: ["q"], properties: { q: { type: "string", description: "City or name" } } } } }] }, [{ message: { role: "assistant", tool_calls: [{ id: "c1", function: { name: "search_directory", arguments: "{\"q\":\"Lyon\"}" } }] } }]),
      w2: ok({ messages: [{ role: "user", content: "Find Lyon promoters" }, { role: "assistant", tool_calls: [{ id: "c1", function: { name: "search_directory", arguments: "{\"q\":\"Lyon\"}" } }] }, { role: "tool", tool_call_id: "c1", content: "{\"count\":3,\"promoters\":[{\"name\":\"Le Sucre\"}]}" }] }, [{ message: { role: "assistant", content: "Done" } }]),
    };
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans: withCalls, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.change(screen.getByLabelText("Search the trace"), { target: { value: "directory" } });
    let tree = screen.getByRole("tree", { name: "Trace steps" });
    fireEvent.click(within(tree).getByText("search_directory").closest("[role=treeitem]")!);
    let card = screen.getByRole("dialog", { name: "Step search_directory" });
    fireEvent.click(within(card).getByText("Show its schema, its arguments and the result the model received"));
    const input = within(card).getByRole("tree", { name: "Input" });
    expect(input).toHaveTextContent('"q": "Lyon"');
    expect(within(card).getByText("match the schema")).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("radio", { name: "Table" }));
    expect(within(card).getByRole("table")).toHaveTextContent('q*string"Lyon"');
    fireEvent.click(within(card).getByRole("tab", { name: "Output" }));
    expect(within(card).getByRole("tree", { name: "Output" })).toHaveTextContent('"count": 3');
    fireEvent.click(within(card).getByRole("radio", { name: "Structure" }));
    expect(within(card).getByText("array of 1")).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("tab", { name: "Schema" }));
    expect(within(card).getByText("Find promoters by city")).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("radio", { name: "JSON" }));
    expect(within(card).getByRole("tree", { name: "Input schema" })).toHaveTextContent('"required": [');
    expect(within(card).getByText(/inferred from this result/)).toBeInTheDocument();
    expect(within(card).getByRole("tree", { name: "Output schema" })).toHaveTextContent('"promoters": {');

    fireEvent.change(screen.getByLabelText("Search the trace"), { target: { value: "haiku" } });
    tree = screen.getByRole("tree", { name: "Trace steps" });
    const calls = within(tree).getAllByText("Model call");
    fireEvent.click(calls[calls.length - 1].closest("[role=treeitem]")!);
    card = screen.getByRole("dialog", { name: "Step Model call" });
    fireEvent.click(within(card).getByText("Show what changed since the agent's previous call"));
    expect(within(card).getByText(/1 message unchanged/)).toBeInTheDocument();
    expect(within(card).getAllByText("added").length).toBe(2);
    state.contents = {};
  });
});


describe("Search inside traces", () => {
  it("narrows the list to the traces where a tool failed with a given error", () => {
    state.list = { isLoading: false, error: null, isFetching: false, refetch: vi.fn(), data: { has_more: false, items: [] } };
    render(<MemoryRouter initialEntries={["/traces?tool=mcp.gmail_create_draft&tool_failed=true&error=english&min_cost=0.5"]}><TracesList /></MemoryRouter>);
    expect(state.lastFilters).toMatchObject({ tool: "mcp.gmail_create_draft", toolFailed: true, errorText: "english", minCostUsd: 0.5 });
    expect(screen.getByRole("button", { name: /Search inside traces/ })).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByLabelText("error contains")).toHaveValue("english");
  });
});

describe("Tools and models in Traces", () => {
  it("shows how each tool is used for the app picked, and opens one with links to its traces and failures", () => {
    globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
    const usage = (name: string, calls: number, errors: number) => ({
      name, kind: "tool", calls, direct: calls, via_discovery: 0, share: 0.5, turns: 2, turn_share: 0.5, sessions: 1, users: 1, per_turn_avg: 1, per_turn_max: 1,
      loop_turns: 0, errors, error_rate: errors / calls, retried_after_failure: 0, recovered_after_failure: 0, declined: 0, pending: 0, interrupted: 0,
      next_input: { measured: 4, grouped: 0, avg: 100, p50: 100, p95: 100, max: 100, total: 400, share: 0.5, sizes: [4, 0, 0, 0, 0] },
      latency: { avg: 100, p50: 100, p95: 100, max: 100, total: 400, share: 0.5, approval_wait: 0 },
      error_groups: errors ? [{ message: "Write this mail in English", count: errors, trace_id: "t-1" }] : [], before: [], after: [], trend: [], first_ns: 1, last_ns: 2, recent_traces: [],
    });
    state.tools = { isLoading: false, error: null, data: { hours: 24, spans: 8, complete: true, bucket: "day", turns: 4, turns_with_tools: 4, calls: 8, errors: 1, next_input_tokens: 800, tool_ms: 800, calls_per_turn: 2, trend: [],
      tools: [usage("mcp.gmail_create_draft", 4, 1), usage("mcp.search_directory", 4, 0)],
      discovery: { searches: 0, search_turns: 0, searches_per_turn: 0, executes: 0, execute_errors: 0, reached: [], queries: [], unknown_tools: [] }, findings: [] } };
    state.list = { isLoading: false, error: null, isFetching: false, refetch: vi.fn(), data: { has_more: false, items: [] } };
    render(<MemoryRouter initialEntries={["/traces?view=tools&app_id=shop"]}><TracesList /></MemoryRouter>);
    expect(screen.getByRole("tab", { name: /Tools/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByText("1 failing")).toBeInTheDocument();
    expect(state.toolsAsked).toContainEqual({ h: { hours: 24 }, app: "shop" });
    expect(state.toolsAsked).toContainEqual({ h: { from: expect.any(String), to: expect.any(String) }, app: "shop" });
    const row = screen.getByText("mcp.gmail_create_draft").closest("tr")!;
    expect(within(row).getByText("25%")).toBeInTheDocument();
    fireEvent.click(row);
    expect(within(screen.getByRole("dialog")).getByRole("link", { name: "Traces where it failed" })).toHaveAttribute("href", "/traces?period=24h&tool=mcp.gmail_create_draft&tool_failed=true");
  });
});

describe("Trace detail, runtime events", () => {
  it("marks a compaction that freed nothing on the waterfall, flags it, and lists it in the turn's card", async () => {
    const withEvents: TraceSpan[] = spans.map((x) =>
      x.span_id === "root"
        ? {
            ...x,
            events: [
              { name: "context measured", time_ns: ms(1000), attributes: { "tide.context.tokens": 240000, "tide.context.limit": 251904, "tide.context.pressure": 0.95 } },
              { name: "context compacted", time_ns: ms(1500), attributes: { "tide.compact.tokens_before": 240000, "tide.compact.tokens_freed": 0, "tide.compact.tokens_after": 240000, "tide.compact.messages_dropped": 0, "tide.compact.reason": "threshold", "tide.compact.measured_tokens": 240000, "tide.compact.trigger_tokens": 238904 } },
              { name: "summary prepared", time_ns: ms(8500), attributes: { "tide.summary.input_tokens": 180000 } },
            ],
          }
        : x,
    );
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans: withEvents, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    const said = screen.getByRole("list", { name: "What happened" });
    expect(within(said).getByText("Compaction freed nothing")).toBeInTheDocument();
    expect(within(said).getByText("Context at 95% of the limit")).toBeInTheDocument();
    const tree = screen.getByRole("tree", { name: "Trace steps" });
    expect(within(tree).getByLabelText("Compaction freed nothing")).toBeInTheDocument();
    expect(within(tree).getByLabelText("Summary prepared")).toBeInTheDocument();

    fireEvent.click(within(said).getByText("Compaction freed nothing"));
    const card = await screen.findByRole("dialog", { name: "Step assistant" });
    expect(within(card).getByText("Runtime events")).toBeInTheDocument();
    expect(within(card).getByText(/240k → 240k, 0 messages dropped/)).toBeInTheDocument();
  });
});

describe("Traces window", () => {
  it("offers windows up to how long the gateway keeps traces", () => {
    state.list = { isLoading: false, error: null, isFetching: false, refetch: vi.fn(), data: { has_more: false, items: [], retention_days: 30 } };
    render(<MemoryRouter><TracesList /></MemoryRouter>);
    const presets = within(screen.getByRole("group", { name: "Period" })).getAllByRole("button").map((b) => b.textContent);
    expect(presets).toEqual(["1 h", "24 h", "7 days", "30 days", "Custom"]);
  });
});

describe("Traces kept forever", () => {
  it("offers every window up to all time when the gateway never deletes traces", () => {
    state.list = { isLoading: false, error: null, isFetching: false, refetch: vi.fn(), data: { has_more: false, items: [], retention_days: 0 } };
    render(<MemoryRouter><TracesList /></MemoryRouter>);
    const presets = within(screen.getByRole("group", { name: "Period" })).getAllByRole("button").map((b) => b.textContent);
    expect(presets).toEqual(["1 h", "24 h", "7 days", "30 days", "90 days", "1 year", "All time", "Custom"]);
  });
});

describe("Call content", () => {
  it("shows what a model call received and answered, message by message, when the gateway keeps it", async () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    state.content = {
      isLoading: false,
      error: null,
      data: {
        input: JSON.stringify({ model: "m", tools: [{}, {}], messages: [{ role: "system", content: "You are the booking assistant." }, { role: "user", content: "Confirm Lyon by mail" }] }),
        output: JSON.stringify([{ message: { role: "assistant", content: "", tool_calls: [{ function: { name: "gmail_create_draft", arguments: "{\"to\":\"lyon@club.test\"}" } }] } }]),
        input_bytes: 200, output_bytes: 120, truncated: false,
      },
    };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.click(within(screen.getByRole("tree", { name: "Trace steps" })).getByText("Model call").closest("[role=treeitem]")!);
    const card = screen.getByRole("dialog", { name: "Step Model call" });
    fireEvent.click(within(card).getByText("Show what the model received and answered"));
    expect(within(card).getByText(/2 messages · 2 tools offered/)).toBeInTheDocument();
    expect(within(card).getByText("Confirm Lyon by mail")).toBeInTheDocument();
    expect(within(card).getByText(/gmail_create_draft\(\{"to":"lyon@club.test"\}\)/)).toBeInTheDocument();
  });
});

describe("Context growth in the waterfall", () => {
  it("shows the context each model call received and a panel per agent", () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(screen.getAllByText(/ctx 61k/).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: "Context" }));
    const lanes = screen.getByRole("region", { name: "Context per agent" });
    expect(within(lanes).getByText("assistant")).toBeInTheDocument();
    expect(within(lanes).getByText(/61k/)).toBeInTheDocument();
  });
});

describe("Understanding a failure", () => {
  it("lists an agent's failed steps with their reason and opens one with its whole message", async () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    const tree = screen.getByRole("tree", { name: "Trace steps" });
    fireEvent.click(within(tree).getByText("mail_writer").closest("[role=treeitem]")!);
    const card = screen.getByRole("dialog", { name: "Step mail_writer" });
    expect(within(card).getByText("Failed steps (1)")).toBeInTheDocument();
    expect(within(card).getByText(/The agent stopped right after a failed step/)).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("button", { name: /gmail_create_draft/ }));
    const step = await screen.findByRole("dialog", { name: "Step gmail_create_draft" });
    expect(within(step).getByText("The tool answered with an error")).toBeInTheDocument();
    expect(within(step).getByText("Write this mail in English")).toBeInTheDocument();
  });
});

describe("A red segment in an agent's bar", () => {
  it("opens the failed step it stands for, with its reason", async () => {
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    const { container } = render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.click(container.querySelector('[data-part="wd"]')!);
    const step = await screen.findByRole("dialog", { name: "Step gmail_create_draft" });
    expect(within(step).getByText("Why it failed")).toBeInTheDocument();
    expect(within(step).getByText("Write this mail in English")).toBeInTheDocument();
  });
});


describe("A problem the agent reported", () => {
  it("marks its step, shows the report on it and lists it on the agent that made it", async () => {
    const report = sp("wr", "w", "tool context_builder__report_problem", 3600, 3610, { attributes: {
      "runtime.report.summary": "The draft tool refuses every mail to this promoter", "runtime.report.tried": "Answer the Lyon offer",
      "runtime.report.blocker": "gmail_create_draft says: Write this mail in English", "runtime.report.severity": "blocking", "runtime.report.needs": "The contact's language",
    } });
    state.list = { data: { items: [], has_more: false } };
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans: [...spans, report], truncated: false }, refetch: vi.fn() };
    render(
      <MemoryRouter initialEntries={[`/traces/${T}`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    const tree = screen.getByRole("tree", { name: "Trace steps" });
    expect(within(tree).getByText("reported a problem")).toBeInTheDocument();
    fireEvent.click(within(tree).getByText("mail_writer").closest("[role=treeitem]")!);
    const agent = screen.getByRole("dialog", { name: "Step mail_writer" });
    expect(within(agent).getByText("Problems reported (1)")).toBeInTheDocument();
    fireEvent.click(within(agent).getByRole("button", { name: /refuses every mail/ }));
    const step = await screen.findByRole("dialog", { name: /Step .*report_problem/ });
    const section = within(step).getByText("Problem reported by the agent").parentElement!;
    expect(within(section).getByText("blocking")).toBeInTheDocument();
    expect(section).toHaveTextContent("Trying toAnswer the Lyon offer");
    expect(section).toHaveTextContent("Blocked bygmail_create_draft says: Write this mail in English");
    expect(section).toHaveTextContent("NeedsThe contact's language");
  });
});

describe("Feedback", () => {
  it("shows a user's bad rating on its trace and adds a reviewer's note on the selected step", () => {
    state.detail = { isLoading: false, error: null, data: { trace_id: T, spans, truncated: false }, refetch: vi.fn() };
    feedback.added = [];
    feedback.reviewed = [];
    render(
      <MemoryRouter initialEntries={[`/traces/${T}?step=wd`]}>
        <Routes><Route path="/traces/:traceId" element={<TraceDetail />} /></Routes>
      </MemoryRouter>,
    );
    fireEvent.mouseDown(screen.getByRole("tab", { name: /Feedback/ }));
    expect(screen.getByText("It wrote to the wrong promoter")).toBeInTheDocument();
    expect(screen.getByText("Rating from ada@example.com")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Mark reviewed" }));
    expect(feedback.reviewed).toEqual([{ id: 7, reviewed: true }]);

    const form = screen.getByRole("form", { name: "Add a note" });
    expect(within(form).getByRole("button", { name: "Add note" })).toBeDisabled();
    fireEvent.click(within(form).getByRole("button", { name: /bad/ }));
    fireEvent.change(within(form).getByLabelText("Label"), { target: { value: "wrong recipient" } });
    fireEvent.change(within(form).getByLabelText("Comment"), { target: { value: "find_deal matched two deals" } });
    expect(within(form).getByText(/gmail_create_draft/)).toBeInTheDocument();
    fireEvent.click(within(form).getByRole("button", { name: "Add note" }));
    expect(feedback.added).toEqual([{ score: -1, label: "wrong recipient", comment: "find_deal matched two deals", span_id: "wd" }]);
  });

  it("lists the bad ratings left to review, with who sent them, and marks one reviewed", () => {
    feedback.list = [rating];
    feedback.reviewed = [];
    render(<MemoryRouter initialEntries={["/traces?view=feedback"]}><TracesList /></MemoryRouter>);
    expect(screen.getByRole("tab", { name: /Feedback/ })).toHaveTextContent("1 to review");
    expect(feedback.lastFilter).toEqual(expect.objectContaining({ rating: "negative", status: "to_review" }));
    const row = screen.getByText("It wrote to the wrong promoter").closest("tr")!;
    expect(within(row).getByText(/ada@example.com/)).toBeInTheDocument();
    expect(within(row).getByRole("link", { name: "Open trace" })).toHaveAttribute("href", `/traces/${T}`);
    expect(within(row).getByRole("link", { name: "s1" })).toHaveAttribute("href", "/sessions/s1");
    fireEvent.click(within(row).getByRole("button", { name: /Mark reviewed/ }));
    expect(feedback.reviewed).toEqual([{ id: 7, reviewed: true }]);
    fireEvent.click(screen.getByRole("radio", { name: "Reviewers' notes" }));
    expect(feedback.lastFilter).toEqual(expect.objectContaining({ kind: "note" }));
  });
});
