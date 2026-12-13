import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import Datasets, { DatasetDetail } from "./Datasets";
import { AddToDataset } from "@/components/admin/AddToDataset";

const { calls, mutation } = vi.hoisted(() => {
  const calls: { kind: string; arg: unknown }[] = [];
  const mutation = (kind: string, data?: unknown) => () => ({
    mutate: (arg: unknown, o?: { onSuccess?: (d: unknown) => void }) => { calls.push({ kind, arg }); o?.onSuccess?.(data); },
    mutateAsync: async (arg: unknown) => { calls.push({ kind, arg }); return data; },
    reset: () => {},
    isPending: false,
    error: null,
    data,
  });
  return { calls, mutation };
});

const datasets = [
  { id: 4, name: "Mail drafting", description: "Mails the agent could not draft", cases: 2, complete_cases: 1, cases_with_events: 1, created_at: "2026-12-13T08:00:00Z", updated_at: "2026-12-13T09:00:00Z" },
];
const cases = [
  { id: 11, dataset_id: 4, session_id: "s-blitz", app_id: "booking", title: "Find the Blitz deal", reason: "failure", note: "draft_mail refused", turns: 2, tool_calls: 2, complete: true, gaps: [], source_cost_usd: 0.012, events_bytes: 120, created_at: "2026-12-13T08:30:00Z" },
  { id: 10, dataset_id: 4, session_id: "s-paris", title: "Book Paris", reason: "bad_feedback", turns: 1, tool_calls: 0, complete: false, gaps: ["turn 1: the last model call was cut at the content size limit"], source_cost_usd: 0.4, events_bytes: 0, created_at: "2026-12-13T08:10:00Z" },
];
const view = {
  format: "tide.case.v1",
  source: { kind: "gateway", session_id: "s-blitz", captured_at: "2026-12-13T08:30:00Z", complete: true },
  turns: [
    { trace_id: "1a".repeat(16), at: "2026-12-13T08:00:00Z", user: "Find the Blitz deal", steps: [{ tool: "find_deal", args: '{"venue":"Blitz"}', result: '{"deal_id":"42"}' }], answer: "Deal 42 is the Blitz show.", model: "gpt-4o", model_calls: 2, cost_usd: 0.004, duration_ms: 1200 },
    { trace_id: "2b".repeat(16), at: "2026-12-13T08:01:00Z", user: "Draft the mail to them", steps: [{ tool: "draft_mail", args: '{"deal_id":"42"}', result: '{"status":"error","error":{"message":"Write this mail in English"}}', error: true }], answer: "I could not draft it.", model: "gpt-4o", model_calls: 2, cost_usd: 0.008, duration_ms: 2100 },
  ],
};

vi.mock("@/lib/api/datasets", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/datasets")>()),
  useDatasets: () => ({ isLoading: false, error: null, data: { datasets } }),
  useDataset: () => ({ isLoading: false, error: null, data: datasets[0] }),
  useDatasetCases: () => ({ isLoading: false, isFetching: false, error: null, data: { items: cases } }),
  useDatasetCase: (_: number, id?: number) => ({ isLoading: false, error: null, data: id ? { case: cases[0], view } : undefined }),
  useCreateDataset: mutation("create", { id: 5, name: "Refunds" }),
  useDeleteDataset: mutation("delete dataset"),
  useDeleteCase: mutation("delete case"),
  useAddCase: mutation("add case", { id: 12, turns: 3, tool_calls: 4, complete: false }),
}));

beforeEach(() => {
  calls.length = 0;
});

describe("Datasets", () => {
  it("lists the datasets with how many of their cases are complete", () => {
    render(<MemoryRouter><Datasets /></MemoryRouter>);
    const row = screen.getByRole("link", { name: "Mail drafting" }).closest("tr")!;
    expect(within(row).getByText("Mails the agent could not draft")).toBeInTheDocument();
    expect(within(row).getAllByText("1")).toHaveLength(2);
    expect(within(row).getByText("2")).toBeInTheDocument();
  });

  it("shows a case turn by turn, with the failed tool call and what was not kept", () => {
    render(
      <MemoryRouter initialEntries={["/datasets/4"]}>
        <Routes><Route path="/datasets/:id" element={<DatasetDetail />} /></Routes>
      </MemoryRouter>,
    );
    const partial = screen.getByText("Book Paris").closest("tr")!;
    expect(within(partial).getByText("partial")).toBeInTheDocument();
    expect(within(partial).getByText("A user rated it bad")).toBeInTheDocument();
    fireEvent.click(within(partial).getByRole("button", { name: "Remove this case" }));
    expect(calls).toContainEqual({ kind: "delete case", arg: { dataset: 4, id: 10 } });

    fireEvent.click(screen.getByText("Find the Blitz deal"));
    const sheet = screen.getByRole("dialog");
    const second = within(sheet).getByRole("region", { name: "Turn 2" });
    expect(within(second).getByText("Draft the mail to them")).toBeInTheDocument();
    expect(within(second).getByText("draft_mail")).toBeInTheDocument();
    expect(within(second).getByText("failed")).toBeInTheDocument();
    expect(within(sheet).getByText(/draft_mail refused/)).toBeInTheDocument();

  });

  it("adds a failed conversation to a new dataset in one step", async () => {
    render(<MemoryRouter><AddToDataset sessionId="s-blitz" reason="failure" /></MemoryRouter>);
    fireEvent.click(screen.getByRole("button", { name: /Add to a dataset/ }));
    fireEvent.change(screen.getByLabelText("Dataset"), { target: { value: "__new__" } });
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Refunds" } });
    expect(screen.getByLabelText("Why")).toHaveValue("failure");
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    await waitFor(() => expect(screen.getByRole("link", { name: "Refunds" })).toHaveAttribute("href", "/datasets/5"));
    expect(calls).toEqual([
      { kind: "create", arg: { name: "Refunds", description: "" } },
      { kind: "add case", arg: { dataset: 5, session_id: "s-blitz", trace_id: undefined, reason: "failure", note: undefined } },
    ]);
    expect(screen.getByText(/some parts were not kept/)).toBeInTheDocument();
  });
});
