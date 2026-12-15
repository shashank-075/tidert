/**
 * Live-shape rendering test for the Usage page.
 *
 * The hooks are mocked with the EXACT response shape returned by
 * /admin/usage/* (verified by curl on 2026-05-07 against a live
 * gateway). Any drift between the API and the page becomes a
 * test failure here instead of a runtime crash in the browser.
 */
import { describe, it, expect, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Usage from "./Usage";

// Recharts 2.x doesn't render in jsdom without an explicit width/height
// since ResponsiveContainer uses ResizeObserver. Stub it so we get the
// charts in the DOM tree (we don't validate pixel layout, just that the
// React tree renders without throwing).
vi.mock("recharts", async () => {
  const actual = await vi.importActual<typeof import("recharts")>("recharts");
  return {
    ...actual,
    ResponsiveContainer: ({ children }: { children: React.ReactNode }) => (
      <div data-testid="responsive-container" style={{ width: 800, height: 300 }}>
        {children}
      </div>
    ),
  };
});

// Mock the data hooks with the exact shape the gateway returns.
vi.mock("@/lib/api/auth", async () => ({
  ...(await vi.importActual<typeof import("@/lib/api/auth")>("@/lib/api/auth")),
  useUserDirectory: () => ({ data: undefined, isLoading: false, error: null }),
}));

vi.mock("@/lib/api/usage", () => ({
  useUsageByApp: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageCacheStats: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageFailoverStats: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageRequestsAdmin: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageServedBy: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageTopUsersMonth: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageTruncationStats: () => ({ data: undefined, isLoading: false, error: null }),
  useUsageSummary: () => ({
    data: {
      window: { from: "2026-05-01", to: "2026-05-07", label: "month_to_date" },
      active_users: 2,
      totals: { requests: 852, tokens_total: 202194, cost_usd: 0.051766, cache_hit_rate: 0.62, cache_read_tokens: 120000 },
    },
    isLoading: false,
  }),
  useUsageTimeline: () => ({
    data: {
      metric: "cost_usd",
      days: 30,
      series: [
        { date: "2026-04-08", value: 0 },
        { date: "2026-04-09", value: 0.001 },
        { date: "2026-04-10", value: 0.012 },
        { date: "2026-04-11", value: 0.005 },
      ],
    },
    isLoading: false,
  }),
  useUsageTopUsers: () => ({
    data: {
      metric: "cost_usd",
      days: 30,
      users: [
        { user_id: "d117b18fa131482b802acbb6aa82318a", value: 0.045 },
        { user_id: "abc123def456789012345678901234ab", value: 0.006 },
      ],
    },
    isLoading: false,
  }),
  useUsageTopProviders: () => ({
    data: {
      days: 30,
      providers: [
        {
          provider: "github_copilot",
          requests: 371,
          tokens_total: 123445,
          tokens_input: 115842,
          tokens_output: 7603,
          cost_usd: 0.0,
          users: 2,
        },
        {
          provider: "deepseek",
          requests: 294,
          tokens_total: 71818,
          tokens_input: 61680,
          tokens_output: 10138,
          cost_usd: 0.026186,
          users: 2,
        },
        {
          provider: "anthropic",
          requests: 31,
          tokens_total: 4292,
          tokens_input: 3368,
          tokens_output: 924,
          cost_usd: 0.023964,
          users: 1,
        },
      ],
    },
    isLoading: false,
  }),
  useUsageTopModels: () => ({
    data: {
      days: 30,
      models: [
        {
          model: "github_copilot/gpt-5-mini",
          provider: "unknown",
          requests: 27,
          tokens_total: 112332,
          tokens_input: 107130,
          tokens_output: 5202,
          cost_usd: 0.0,
          users: 2,
        },
        {
          model: "deepseek/deepseek-chat",
          provider: "deepseek",
          requests: 262,
          tokens_total: 68325,
          tokens_input: 59155,
          tokens_output: 9170,
          cost_usd: 0.026052,
          users: 2,
        },
      ],
    },
    isLoading: false,
  }),
  useUsageByMonth: () => ({
    data: {
      months: 6,
      series: [
        { month: "2025-12-01", requests: 0, tokens_total: 0, cost_usd: 0, active_users: 0 },
        { month: "2026-01-01", requests: 0, tokens_total: 0, cost_usd: 0, active_users: 0 },
        { month: "2026-02-01", requests: 10, tokens_total: 5000, cost_usd: 0.001, active_users: 1 },
        { month: "2026-03-01", requests: 50, tokens_total: 20000, cost_usd: 0.005, active_users: 1 },
        { month: "2026-04-01", requests: 200, tokens_total: 80000, cost_usd: 0.012, active_users: 2 },
        { month: "2026-05-01", requests: 852, tokens_total: 202194, cost_usd: 0.051766, active_users: 2 },
      ],
    },
    isLoading: false,
  }),
  useUsageLatencyStats: () => ({
    data: {
      days: 7,
      providers: [
        { provider: "github_copilot", samples: 443, p50_ms: 1375, p95_ms: 8937, p99_ms: 14533, max_ms: 39703 },
        { provider: "deepseek", samples: 295, p50_ms: 891, p95_ms: 4000, p99_ms: 9347, max_ms: 175608 },
        { provider: "openai", samples: 96, p50_ms: 1069, p95_ms: 2202, p99_ms: 3537, max_ms: 5733 },
      ],
    },
    isLoading: false,
  }),
  useUsageErrorBreakdown: () => ({
    data: {
      days: 7,
      total_requests: 927,
      errors: [
        { provider: "anthropic", error_class: "RateLimitError", count: 3 },
        { provider: "openai", error_class: "AuthenticationError", count: 1 },
      ],
    },
    isLoading: false,
  }),
  useUsageTimelineStacked: () => ({
    data: {
      dimension: "provider" as const,
      metric: "tokens_total" as const,
      days: 7,
      top_dimensions: ["github_copilot", "deepseek", "anthropic"],
      series: [
        { date: "2026-05-06", dimension: "github_copilot", value: 50000 },
        { date: "2026-05-06", dimension: "deepseek", value: 30000 },
        { date: "2026-05-07", dimension: "github_copilot", value: 60000 },
        { date: "2026-05-07", dimension: "deepseek", value: 20000 },
      ],
    },
    isLoading: false,
  }),
  useUsageHourlyHeatmap: () => ({
    data: {
      days: 7,
      cells: Array.from({ length: 168 }, (_, i) => ({
        dow: Math.floor(i / 24) + 1,
        hour: i % 24,
        requests: i % 13 === 0 ? 50 : 0,
        tokens: i % 13 === 0 ? 5000 : 0,
      })),
    },
    isLoading: false,
  }),
}));

function renderUsage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <Usage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("Usage page", () => {
  it("renders the month-to-date stat cards, cache share and cost per request included", () => {
    renderUsage();
    expect(screen.getByText("Active users")).toBeInTheDocument();
    expect(screen.getByText("Requests")).toBeInTheDocument();
    expect(screen.getByText("Tokens")).toBeInTheDocument();
    expect(screen.getByText("Billed")).toBeInTheDocument();

    expect(screen.getByText("852")).toBeInTheDocument();    // requests
    expect(screen.getByText("202.2k")).toBeInTheDocument(); // tokens 202194 → 202.2k
    expect(screen.getByText("$0.051766")).toBeInTheDocument();
    expect(screen.getByText("Read from cache")).toBeInTheDocument();
    expect(screen.getByText("62%")).toBeInTheDocument();
    expect(screen.getByText("Cost per request")).toBeInTheDocument();
    expect(screen.getByText("$0.000061")).toBeInTheDocument(); // 0.051766 / 852
    // A gateway that sends no provider cost shows no margin card.
    expect(screen.queryByText("Margin")).toBeNull();
  });

  it("offers every period up to all time, and no chart stops at 90 days", () => {
    renderUsage();
    expect(screen.getByRole("combobox", { name: "Metric of the charts" })).toBeInTheDocument();
    const period = screen.getByRole("group", { name: "Period" });
    for (const label of ["24 h", "7 days", "30 days", "90 days", "1 year", "All time"]) {
      expect(within(period).getByRole("button", { name: label })).toBeInTheDocument();
    }
    fireEvent.click(within(period).getByRole("button", { name: "1 year" }));
    expect(within(period).getByRole("button", { name: "1 year" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getAllByText(/last 1 year/).length).toBeGreaterThan(0);
    expect(screen.queryByText(/last 90 days/)).not.toBeInTheDocument();
  });

  it("renders the 5 chart card eyebrows", () => {
    renderUsage();
    expect(screen.getByText(/timeline · cost_usd/i)).toBeInTheDocument();
    expect(screen.getByText(/top users · cost_usd/i)).toBeInTheDocument();
    expect(screen.getByText(/top providers/i)).toBeInTheDocument();
    expect(screen.getByText(/top models/i)).toBeInTheDocument();
    expect(screen.getByText(/monthly trend/i)).toBeInTheDocument();
  });

  it("renders the top providers breakdown table with real labels", () => {
    renderUsage();
    // Provider names also appear in the latency table now, so they
    // match multiple times. We just assert ≥ 1 match.
    expect(screen.getAllByText("github_copilot").length).toBeGreaterThan(0);
    expect(screen.getAllByText("deepseek").length).toBeGreaterThan(0);
    expect(screen.getAllByText("anthropic").length).toBeGreaterThan(0);
  });

  it("renders the top models breakdown with provider sublabel", () => {
    renderUsage();
    expect(screen.getByText("github_copilot/gpt-5-mini")).toBeInTheDocument();
    expect(screen.getByText("deepseek/deepseek-chat")).toBeInTheDocument();
  });

  it("formats requests and cost on each breakdown row", () => {
    renderUsage();
    // 371 req shown as locale-formatted on the github_copilot row
    expect(screen.getByText("371 req")).toBeInTheDocument();
    expect(screen.getByText("294 req")).toBeInTheDocument();
    // costs formatted to 4 decimals
    expect(screen.getByText("$0.0262")).toBeInTheDocument(); // deepseek 0.026186 → $0.0262
    expect(screen.getByText("$0.0240")).toBeInTheDocument(); // anthropic 0.023964 → $0.0240
  });

  it("does not throw when rendering the double-axis monthly chart", () => {
    // The monthly chart uses two YAxis with yAxisId. If the recharts
    // wiring is wrong, render throws here.
    expect(() => renderUsage()).not.toThrow();
  });

  it("renders the 4 advanced analytics card eyebrows", () => {
    renderUsage();
    expect(screen.getByText(/timeline by provider/i)).toBeInTheDocument();
    expect(screen.getByText(/latency by provider/i)).toBeInTheDocument();
    expect(screen.getByText(/errors by provider/i)).toBeInTheDocument();
    expect(screen.getByText(/hourly heatmap/i)).toBeInTheDocument();
  });

  it("renders the latency table with p50/p95/p99 columns + ms values", () => {
    renderUsage();
    // table header columns
    expect(screen.getByText("p50")).toBeInTheDocument();
    expect(screen.getByText("p95")).toBeInTheDocument();
    expect(screen.getByText("p99")).toBeInTheDocument();
    // 1375ms -> "1.4s", 8937ms -> "8.9s"
    expect(screen.getByText("1.4s")).toBeInTheDocument();
    expect(screen.getByText("8.9s")).toBeInTheDocument();
  });

  it("renders the errors table with error_class labels", () => {
    renderUsage();
    expect(screen.getByText("RateLimitError")).toBeInTheDocument();
    expect(screen.getByText("AuthenticationError")).toBeInTheDocument();
  });

  it("renders the heatmap with 7 day-of-week labels", () => {
    renderUsage();
    expect(screen.getByText("Mon")).toBeInTheDocument();
    expect(screen.getByText("Sun")).toBeInTheDocument();
  });
});
