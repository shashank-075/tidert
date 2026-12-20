import { describe, it, expect, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Overview from "./Overview";

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;

const requestPages: (string | undefined)[] = [];

const empty = { data: undefined, isLoading: false, error: null };
const today = new Date().toISOString().slice(0, 10);
const daysAgo = (n: number) => {
  const d = new Date();
  d.setUTCDate(d.getUTCDate() - n);
  return d.toISOString().slice(0, 10);
};

vi.mock("recharts", async () => {
  const actual = await vi.importActual<typeof import("recharts")>("recharts");
  return { ...actual, ResponsiveContainer: ({ children }: { children: React.ReactNode }) => <div style={{ width: 800, height: 300 }}>{children}</div> };
});
vi.mock("@/lib/api/auth", () => ({ useUserDirectory: () => ({ data: new Map([["acme:fred", { id: "acme:fred", email: "fred@agency.test", display_name: null }]]) }) }));
vi.mock("@/lib/api/health", () => ({ useHealthz: () => empty, useReadyz: () => empty }));
vi.mock("@/lib/api/costcap", () => ({
  useCostCap: () => empty,
  useUpdateCostCap: () => ({ mutate: vi.fn(), isPending: false }),
  useDisableCostCap: () => ({ mutate: vi.fn(), isPending: false }),
}));
vi.mock("@/lib/api/live", () => ({
  useLiveDispatch: () => ({
    connected: true,
    error: null,
    data: { instance: "i1", observed_at: "", inflight: 2, blocked_count: 1, credentials: 1, rows: [{ cred_id: "cred-1", inflight: 2, total_dispatched: 40, consecutive_429s: 3, blocked: true, blocked_for_s: 12 }] },
  }),
}));
vi.mock("@/lib/api/config", () => ({ useCredentials: () => ({ data: { rows: [{ id: "cred-1", provider_slug: "anthropic", label: "main" }] } }) }));
vi.mock("@/lib/api/usage", () => ({
  useUsageLive: () => ({ data: { requests: 12, cost_usd: 0.5, errors: 0, p50_latency_ms: 1200, p95_latency_ms: 4000, last_event_at: new Date().toISOString() }, dataUpdatedAt: Date.now() }),
  useLiveSessions: () => ({
    data: { total: 1, sessions: [{ session_id: "conv-42", user_id: "acme:fred", app_id: "support-assistant", model: "claude", calls: 7, agents: 3, tokens: 9000, cost_usd: 0.21, errors: 0, first_call_at: new Date().toISOString(), last_call_at: new Date().toISOString() }] },
  }),
  useUsageAnomalies: () => empty,
  useUsageSummary: (span: unknown) =>
    span && typeof span === "object" && "from" in span
      ? { data: { active_users: 2, totals: { requests: 32, tokens_total: 9000, cost_usd: 20, billed_usd: 20, cache_hit_rate: 0.5, cache_read_tokens: 40000 } } }
      : { data: { active_users: 1, totals: { requests: 40, tokens_total: 12000, tokens_input: 10000, tokens_output: 2000, estimated_requests: 2, cost_usd: 30, billed_usd: 30, cache_hit_rate: 0.9, cache_read_tokens: 9000 } } },
  useUsageTimeline: (metric: string) => ({
    data: { series: metric === "cost_usd" ? [{ date: today, value: 30 }, { date: daysAgo(31), value: 20 }] : [{ date: today, value: 40 }] },
  }),
  useUsageTopUsers: () => ({ data: { users: [{ user_id: "acme:fred", value: 30 }] } }),
  useUsageSessionsList: () => ({
    data: { sessions: [{ session_id: "cfd50750-aaaa", user_id: "acme:fred", app_id: "support-assistant", last_seen_at: new Date().toISOString(), events: 4, prompt_tokens: 100000, completion_tokens: 900, cost_usd: 0.32 }] },
  }),
  useUsageByApp: () => ({ data: { apps: [{ app_id: "support-assistant", cost_usd: 30, requests: 40, users: 1, sessions: 3 }] } }),
  useUsageRequestsAdmin: (opts: { cursor?: string }) => {
    requestPages.push(opts.cursor);
    return {
    isFetching: false,
    data: {
      has_more: !opts.cursor,
      next_cursor: opts.cursor ? undefined : "page-2",
      summary: { requests: 40, prompt_tokens: 100000, cache_read_tokens: 90000, completion_tokens: 2000, cost_usd: 30, distinct_users: 1 },
      items: [{ id: "1", created_at: new Date().toISOString(), user_id: "acme:fred", app_id: "support-assistant", session_id: "cfd50750-aaaa", prompt_tokens: 49760, cache_read_tokens: 49580, completion_tokens: 300, cost_usd: 0.0075 }],
    },
    };
  },
}));

describe("overview", () => {
  it("shows what the period cost, compared with the previous one, who spent it and the latest requests", () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Overview />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getAllByText("$30.00").length).toBeGreaterThan(0);
    const card = (label: string) => screen.getAllByText(label).find((e) => e.className.includes("uppercase"))!.parentElement!;
    const spend = card("Spend");
    expect(spend).toHaveTextContent("$30.00");
    expect(spend).toHaveTextContent("+50%vs the 30 days before");
    expect(card("Read from cache")).toHaveTextContent("90%");
    expect(card("Read from cache")).toHaveTextContent("+40 pts");
    expect(card("Active users")).toHaveTextContent("−50%");
    expect(card("Tokens")).toHaveTextContent("12k");
    expect(card("Tokens")).toHaveTextContent("10k in (9.0k from cache) · 2.0k out · includes 2 requests not measured: the provider sent no usage and the model has no public tokenizer");
    expect(screen.getByText("Spend per day")).toBeTruthy();
    const requestsTab = screen.getByRole("tab", { name: /Requests/ });
    expect(screen.getByRole("tab", { name: /Conversations/ }).getAttribute("aria-selected")).toBe("true");
    fireEvent.mouseDown(requestsTab);
    expect(requestsTab.getAttribute("aria-selected")).toBe("true");
    expect(screen.getByText("All requests →")).toBeTruthy();
    expect(screen.getAllByText("support-assistant").length).toBeGreaterThan(0);
    expect(screen.queryByText(/undefined|NaN/)).toBeNull();
  });

  it("pages through the requests instead of growing the table", () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Overview />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.mouseDown(screen.getByRole("tab", { name: /Requests/ }));
    expect(screen.getByText(/^page 1/)).toBeTruthy();
    fireEvent.click(screen.getByText("next →"));
    expect(requestPages.at(-1)).toBe("page-2");
    expect(screen.getByText(/^page 2/)).toBeTruthy();
    fireEvent.click(screen.getByText("← previous"));
    expect(requestPages.at(-1)).toBeUndefined();
  });

  it("groups the operations panels in one card, one tab at a time", () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Overview />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const ops = screen.getByRole("tablist", { name: "Operations" });
    const names = Array.from(ops.querySelectorAll('[role="tab"]')).map((t) => t.textContent?.replace(/[0-9%]+|off|blocking/g, "").trim());
    expect(names).toEqual(["Live", "Anomalies", "Spend cap", "Health"]);
    expect(screen.getAllByRole("tabpanel").length).toBe(2);
  });

  it("shows who is working right now, each conversation opening its session", () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Overview />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const ops = screen.getByRole("tablist", { name: "Operations" });
    expect(within(ops).getByRole("tab", { name: /Live/ }).getAttribute("aria-selected")).toBe("true");
    expect(screen.getByText("calls on the wire now")).toBeTruthy();
    const row = screen.getAllByRole("link", { name: /fred@agency.test/ }).find((a) => a.getAttribute("href") === "/sessions/conv-42")!;
    expect(row).toBeTruthy();
    expect(within(row).getByText("3 agents")).toBeTruthy();
    expect(within(row).getByText("$0.2100")).toBeTruthy();
  });

  it("turns health red when a provider key is blocked, and names the key", () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Overview />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const health = screen.getByRole("tab", { name: /Health/ });
    expect(within(health).getByLabelText("degraded")).toBeTruthy();
    fireEvent.mouseDown(health);
    expect(screen.getByText("anthropic · main")).toBeTruthy();
    expect(screen.getByText("blocked 12 s")).toBeTruthy();
    expect(screen.getByText("3 rate limits in a row")).toBeTruthy();
  });
});

