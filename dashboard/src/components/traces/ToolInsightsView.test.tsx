import { beforeAll, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { ToolInsightsView } from "./ToolInsightsView";
import { periodOf } from "@/lib/period";

const PERIOD = periodOf(new URLSearchParams("period=24h"), "24h", new Date());

vi.mock("recharts", async (orig) => {
  const real = await orig<typeof import("recharts")>();
  return { ...real, ResponsiveContainer: ({ children }: { children: React.ReactNode }) => <div style={{ width: 400, height: 140 }}>{children}</div> };
});

const now = Date.now() * 1e6;
const trend = [{ at_ns: now - 7.2e12, calls: 3, errors: 1 }, { at_ns: now - 3.6e12, calls: 2, errors: 1 }];
const usage = (name: string, over: Record<string, unknown> = {}) => ({
  name, kind: "tool", calls: 5, direct: 5, via_discovery: 0, share: 0.5, turns: 2, turn_share: 0.66, sessions: 2, users: 1,
  per_turn_avg: 2.5, per_turn_max: 3, per_turn_max_trace: "t-loop", loop_turns: 0, errors: 0, error_rate: 0, retried_after_failure: 0,
  recovered_after_failure: 0, declined: 0, pending: 0, interrupted: 0,
  next_input: { measured: 5, grouped: 1, avg: 1900, p50: 200, p95: 9000, max: 9000, total: 9480, share: 0.9, max_trace: "t-big", sizes: [4, 0, 0, 1, 0] },
  latency: { avg: 300, p50: 300, p95: 900, max: 1200, total: 1500, share: 0.6, slowest_trace: "t-slow", approval_wait: 0 },
  error_groups: [], before: [], after: [], trend, first_ns: now - 7.2e12, last_ns: now - 6e10, recent_traces: ["t-1"], ...over,
});

vi.mock("@/lib/api/traces", () => ({
  tracesDisabled: () => false,
  useToolInsights: () => ({
    isLoading: false,
    error: null,
    data: {
      hours: 24, spans: 10, complete: true, bucket: "hour", turns: 3, turns_with_tools: 3, calls: 10, errors: 3,
      next_input_tokens: 10500, tool_ms: 2500, calls_per_turn: 3.3, trend,
      tools: [
        usage("shop.lookup_order", {
          errors: 2, error_rate: 0.4, retried_after_failure: 2, recovered_after_failure: 2,
          error_groups: [{ message: "No order with this number", count: 2, trace_id: "t-fail", last_ns: now - 6e10 }],
          before: [{ name: "shop.lookup_order", count: 2 }, { name: "shop.refund_order", count: 1 }], after: [{ name: "shop.lookup_order", count: 2 }],
        }),
        usage("shop.refund_order", { calls: 2, via_discovery: 1, direct: 1, declined: 1, share: 0.2, next_input: { measured: 0, grouped: 1, avg: 0, p50: 0, p95: 0, max: 0, total: 0, share: 0, sizes: [0, 0, 0, 0, 0] } }),
      ],
      discovery: {
        searches: 2, search_turns: 2, searches_per_turn: 0.7, executes: 1, execute_errors: 0,
        reached: [{ name: "shop.refund_order", count: 1 }], queries: [{ query: "refund an order", count: 2, trace_id: "t-search" }],
        unknown_tools: [{ name: "shop.cancel_all", count: 1, trace_id: "t-invented" }],
      },
      findings: [
        { severity: "high", kind: "unknown_tool", tool: "shop.cancel_all", title: "Agents called shop.cancel_all, a tool they do not have (1×)", detail: "The model invented the name.", trace_id: "t-invented" },
        { severity: "medium", kind: "failing", tool: "shop.lookup_order", title: "shop.lookup_order fails 40% of its calls", detail: "2 of 5 calls failed.", trace_id: "t-fail" },
      ],
    },
  }),
}));

describe("Tool insights", () => {
  beforeAll(() => {
    globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  });

  it("puts what to look at first above every tool, and says what agents search for and invent", () => {
    render(<MemoryRouter><ToolInsightsView period={PERIOD} /></MemoryRouter>);
    expect(screen.getByText("Agents called shop.cancel_all, a tool they do not have (1×)")).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Open a trace" })[0]).toHaveAttribute("href", "/traces/t-invented");
    const rows = screen.getAllByRole("row").slice(1);
    expect(within(rows[0]).getByText("shop.lookup_order")).toBeInTheDocument();
    expect(within(rows[0]).getByText("40%")).toBeInTheDocument();
    expect(within(rows[0]).getByText("2/2")).toBeInTheDocument();
    expect(within(rows[1]).getByText("1 via search")).toBeInTheDocument();
    expect(within(rows[1]).getByText("1 declined")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: /Discovery/ }));
    expect(screen.getByRole("link", { name: "“refund an order”" })).toHaveAttribute("href", "/traces/t-search");
    expect(screen.getByRole("link", { name: "shop.cancel_all" })).toHaveAttribute("href", "/traces/t-invented");
  });

  it("opens a tool: how it fails, what it puts in the context, where it sits in a turn", () => {
    render(<MemoryRouter><ToolInsightsView period={PERIOD} /></MemoryRouter>);
    fireEvent.click(screen.getAllByRole("row")[1]);
    const sheet = screen.getByRole("dialog");
    expect(within(sheet).getByRole("link", { name: /No order with this number/ })).toHaveAttribute("href", "/traces/t-fail");
    expect(within(sheet).getByText("Called again after failing")).toBeInTheDocument();
    expect(within(sheet).getByText("+1.9k tokens")).toBeInTheDocument();
    expect(within(sheet).getByText("5 of 5 calls measured")).toBeInTheDocument();
    expect(within(sheet).getByText(/1 other calls ran together with other tools and are counted only as a group/)).toBeInTheDocument();
    expect(within(sheet).getByRole("link", { name: "Open the largest" })).toHaveAttribute("href", "/traces/t-big");
    expect(within(sheet).getByText("shop.refund_order")).toBeInTheDocument();
    expect(within(sheet).getByRole("link", { name: "Traces where it failed" })).toHaveAttribute("href", "/traces?period=24h&tool=shop.lookup_order&tool_failed=true");
  });

  it("opens a tool from a finding", () => {
    render(<MemoryRouter><ToolInsightsView period={PERIOD} /></MemoryRouter>);
    fireEvent.click(screen.getAllByRole("button", { name: "See the tool" })[1]);
    expect(within(screen.getByRole("dialog")).getByRole("heading", { name: "shop.lookup_order" })).toBeInTheDocument();
  });
});
