import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Replays, { ReplayDetail, StartReplayDialog } from "./Replays";

const { calls, mutation, state } = vi.hoisted(() => {
  const calls: { kind: string; arg: unknown }[] = [];
  const mutation = (kind: string, data?: unknown) => () => ({
    mutate: (arg: unknown, o?: { onSuccess?: (d: unknown) => void }) => { calls.push({ kind, arg }); o?.onSuccess?.(data); },
    reset: () => {},
    isPending: false,
    isError: false,
    error: null,
  });
  const state = { estimateArgs: [] as unknown[][] };
  return { calls, mutation, state };
});

const run = {
  id: 3, dataset_id: 4, dataset_name: "Heavy conversations", name: "Runtime 2", mode: "recorded", model: "sonnet", messages: 54, budget_usd: 15, estimate_usd: 11.2,
  from_message: 1, spent_usd: 4.5, status: "running", stop_requested: false, runner: "staging", created_by: "admin@example.com", cases: 1, done: 0, failed: 0, experiment: "eval-3",
  created_at: "2026-12-13T10:00:00Z",
};
const result = {
  case_id: 9, position: 1, title: "Pieces of a long week", source_session_id: "s-orig", estimate_usd: 11.2, status: "running", replay_session_id: "s-rep",
  spent_usd: 4.5, verdicts: {}, matches: { exact: 12 },
};
const usage = (cost: number, tokens: number, compaction = 0, tools: { name: string; calls: number; tokens: number }[] = []) => ({
  measured: true, calls: 3, tokens_in: tokens, tokens_out: 100, cache_read_tokens: 0, peak_context_tokens: tokens / 3, cost_usd: cost, compaction_usd: compaction, duration_ms: 20_000, tools,
});
const comparison = {
  result,
  messages: [
    { n: 1, at: "2026-12-02T08:04:00Z", original: usage(2, 1_200_000, 0.3, [{ name: "gmail_get_thread", calls: 2, tokens: 48_000 }]), replay: usage(0.5, 300_000, 0, [{ name: "gmail_get_thread", calls: 2, tokens: 9_000 }]) },
    { n: 2, at: "2026-12-02T08:34:00Z", original: usage(3, 1_800_000, 0.3), replay: usage(1, 500_000, 0.1) },
    { n: 3, at: "2026-12-02T08:47:00Z", original: usage(2.9, 1_700_000) },
  ],
  original: usage(5, 3_000_000, 0.6),
  replay: usage(1.5, 800_000, 0.1),
  compared_messages: 2,
};

vi.mock("recharts", async () => {
  const actual = await vi.importActual<typeof import("recharts")>("recharts");
  return { ...actual, ResponsiveContainer: ({ children }: { children: React.ReactNode }) => <div style={{ width: 800, height: 300 }}>{children}</div> };
});

vi.mock("@/lib/api/evals", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/evals")>()),
  useRuns: () => ({ isLoading: false, isFetching: false, error: null, data: { items: [run] } }),
  useRun: () => ({ isLoading: false, error: null, data: { run, results: [result] } }),
  useComparison: () => ({ isLoading: false, error: null, data: comparison }),
  useEstimate: (...args: unknown[]) => {
    state.estimateArgs.push(args);
    return { isLoading: false, error: null, data: { total_usd: 11.2, unpriced: 0, cases: [{ case_id: 9, title: "Pieces of a long week", session_id: "s-orig", from_message: 1, messages: 54, of_messages: 194, tokens_in: 6_800_000, tokens_out: 20_000, usd: 11.2, method: "original_rate" }] } };
  },
  useStartRun: mutation("start", { id: 3 }),
  useStopRun: mutation("stop"),
}));

vi.mock("@/lib/api/config", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/config")>()),
  useModels: () => ({ data: { rows: [{ alias: "sonnet", kind: "chat", archived_at: null }, { alias: "luna", kind: "chat", archived_at: null }, { alias: "whisper", kind: "audio", archived_at: null }] } }),
}));

beforeEach(() => {
  calls.length = 0;
  state.estimateArgs.length = 0;
});

describe("Replays", () => {
  it("lists each replay with its progress and what it spent of its budget", () => {
    render(<MemoryRouter><Replays /></MemoryRouter>);
    const row = screen.getByRole("link", { name: "Runtime 2" }).closest("tr")!;
    expect(within(row).getByText("Running")).toBeInTheDocument();
    expect(within(row).getByText("0 of 1")).toBeInTheDocument();
    expect(within(row).getByText("$4.50")).toBeInTheDocument();
    expect(within(row).getByText("of $15.00")).toBeInTheDocument();
  });

  it("prices a replay before it starts and starts it with the chosen model, messages and budget", () => {
    render(<MemoryRouter><StartReplayDialog dataset={4} name="Heavy conversations" open onClose={() => {}} /></MemoryRouter>);
    expect(screen.getByText("~$11.20")).toBeInTheDocument();
    expect(screen.getByText(/messages 1 to 54 of 194/)).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "whisper" })).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "sonnet" } });
    fireEvent.change(screen.getByLabelText("From message"), { target: { value: "153" } });
    expect(screen.getByText(/starts with the original's history before it/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Number of messages"), { target: { value: "33" } });
    fireEvent.change(screen.getByLabelText("Budget in USD"), { target: { value: "70" } });
    expect(state.estimateArgs.at(-1)).toEqual([4, "sonnet", 153, 33]);
    fireEvent.click(screen.getByRole("button", { name: /Start · up to \$70.00/ }));
    expect(calls).toEqual([{ kind: "start", arg: { dataset_id: 4, name: "", mode: "recorded", model: "sonnet", from_message: 153, messages: 33, budget_usd: 70 } }]);
  });

  it("sets each replayed message beside its original and can stop the run", () => {
    render(
      <MemoryRouter initialEntries={["/replays/3"]}>
        <Routes><Route path="/replays/:id" element={<ReplayDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(screen.getByText("-70%")).toBeInTheDocument();
    expect(screen.getByText("$3.50 saved")).toBeInTheDocument();
    const table = screen.getAllByRole("table").at(-1)!;
    const second = within(table).getAllByRole("row")[2];
    expect(within(second).getAllByRole("cell")[1]).toHaveTextContent("$3.00 / $1.00");
    expect(within(second).getAllByRole("cell")[4]).toHaveTextContent("20s / 20s");
    const third = within(table).getAllByRole("row")[3];
    expect(within(third).getAllByText(/—/).length).toBeGreaterThan(0);
    fireEvent.click(within(table).getAllByRole("row")[1]);
    expect(within(screen.getByLabelText("Tools then")).getByText("48k")).toBeInTheDocument();
    expect(within(screen.getByLabelText("Tools now")).getByText("9.0k")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Stop/ }));
    expect(calls).toEqual([{ kind: "stop", arg: 3 }]);
    expect(screen.getByRole("link", { name: "Open as an experiment" })).toHaveAttribute("href", "/experiments/eval-3");
  });
});
