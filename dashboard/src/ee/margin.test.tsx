import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import Models from "@/pages/Models";
import { MarginCard } from "./components/MarginCard";

const save = vi.hoisted(() => vi.fn().mockResolvedValue({}));
const row = vi.hoisted(() => ({
  alias: "m1", provider_slug: "openai", real_model_id: "gpt-4o", kind: "chat",
  cost_per_1k_input_tokens: 0.0025, cost_per_1k_output_tokens: 0.01, cost_per_1k_cache_read_tokens: 0, cost_per_1k_cache_write_tokens: 0,
  cost_per_minute_audio: 0, token_multiplier: 1, pricing_source: "auto", markup_percent: 15, price_tiers: [], cost_per_web_search: 0, cost_per_image: 0,
  max_context_tokens: 128000, max_output_tokens: null, is_custom: false, description: "", supports_reasoning: false, reasoning_type: "none",
  reasoning_levels: [], metadata: {}, archived_at: null, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z",
}));
vi.mock("@/lib/api/config", async (orig) => ({
  ...(await orig<typeof import("@/lib/api/config")>()),
  useModels: () => ({ data: { rows: [row], total: 1 }, isLoading: false }),
  useProviders: () => ({ data: { rows: [{ slug: "openai", display_name: "OpenAI" }] } }),
  useUpstreamModels: () => ({ data: undefined }),
  useUpdateModel: () => ({ mutateAsync: save, isPending: false }),
}));

beforeAll(() => {
  globalThis.ResizeObserver = class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
  vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })));
});
beforeEach(() => save.mockClear());

const openEditor = async () => {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter><Models /></MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.click(document.querySelector("svg.lucide-pencil")!.closest("button")!);
  return within(await screen.findByRole("dialog"));
};

describe("model margin", () => {
  it("is shown in the table, edited in the form and saved", async () => {
    const dialog = await openEditor();
    expect(screen.getByText("+15%")).toBeTruthy();
    const field = dialog.getByPlaceholderText("default") as HTMLInputElement;
    expect(field.value).toBe("15");
    fireEvent.change(field, { target: { value: "-25" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith(
        expect.objectContaining({ markup_percent: -25, token_multiplier: 1, cost_per_1k_input_tokens: 0.0025 }),
      ),
    );
  });

  it("goes back to the gateway default when emptied", async () => {
    const dialog = await openEditor();
    fireEvent.change(dialog.getByPlaceholderText("default"), { target: { value: "" } });
    fireEvent.click(dialog.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(save).toHaveBeenCalledWith(expect.objectContaining({ markup_percent: null })));
  });
});

describe("margin card", () => {
  it("gives the amount earned and its share of the cost", () => {
    const totals = { requests: 3, tokens_total: 1, cost_usd: 0.015, upstream_cost_usd: 0.012, margin_usd: 0.003 };
    render(<MarginCard totals={totals as never} period="this month" />);
    expect(screen.getByText("$0.003000")).toBeTruthy();
    expect(screen.getByText("25.0% on cost")).toBeTruthy();
  });
});
