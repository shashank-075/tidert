import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Experiments, { ExperimentDetail } from "./Experiments";

const variant = (name: string, version: string, perMessage: number, cache: number, p95: number) => ({
  variant: name, versions: [version], calls: 30, messages: 10, sessions: 1, cost_usd: perMessage * 10, cost_per_message_usd: perMessage,
  prompt_tokens: 100000, completion_tokens: 2000, cache_read_tokens: cache * 100000, cache_write_tokens: 4000, cache_read_share: cache,
  errors: 0, peak_prompt_tokens: 90000, latency_p50_ms: 1200, latency_p95_ms: p95,
});

vi.mock("@/lib/api/experiments", () => ({
  useExperiments: () => ({ isLoading: false, error: null, data: { experiments: [{ experiment: "memory-tree", variants: 2, calls: 60, sessions: 1, cost_usd: 0.5, first_at: "2026-12-13T10:00:00Z", last_at: "2026-12-13T11:00:00Z" }] } }),
  useExperiment: () => ({
    isLoading: false,
    error: null,
    data: {
      experiment: "memory-tree",
      variants: [variant("baseline", "1.4.0", 0.04, 0.4, 9000), variant("tree-on", "1.5.0", 0.01, 0.8, 6000)],
      sessions: [
        { session_id: "replay-baseline-nicolas", variant: "baseline", calls: 30, messages: 10, cost_usd: 0.4, peak_prompt_tokens: 90000, errors: 0 },
        { session_id: "replay-tree-on-nicolas", variant: "tree-on", calls: 30, messages: 10, cost_usd: 0.1, peak_prompt_tokens: 40000, errors: 0 },
      ],
    },
  }),
  useVersionTrend: () => ({ isLoading: false, data: { points: [{ version: "1.4.0", day: "2026-12-12", calls: 10, messages: 5, cost_usd: 0.2, cost_per_message_usd: 0.04, cache_read_share: 0.4, errors: 0, latency_avg_ms: 1000 }] } }),
}));

beforeEach(() => {
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
});

describe("Experiments", () => {
  it("lists experiments and links each to its comparison", () => {
    render(<MemoryRouter><Experiments /></MemoryRouter>);
    expect(screen.getByRole("link", { name: "memory-tree" })).toHaveAttribute("href", "/experiments/memory-tree");
    expect(screen.getByText("Cost per message, by version")).toBeInTheDocument();
  });

  it("compares each variant with the baseline, metric by metric and conversation by conversation", () => {
    render(
      <MemoryRouter initialEntries={["/experiments/memory-tree"]}>
        <Routes><Route path="/experiments/:name" element={<ExperimentDetail />} /></Routes>
      </MemoryRouter>,
    );
    const row = screen.getByText("Cost per message").closest("tr")!;
    expect(within(row).getByText("−75%")).toHaveClass("text-emerald-400");
    const cache = screen.getByText("Read from cache").closest("tr")!;
    expect(within(cache).getByText("+100%")).toHaveClass("text-emerald-400");
    const nicolas = screen.getByText("nicolas").closest("tr")!;
    expect(within(nicolas).getByText("−75%")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "tree-on" }));
    expect(within(screen.getByText("Cost per message").closest("tr")!).getByText("+300%")).toHaveClass("text-destructive");
  });
});
