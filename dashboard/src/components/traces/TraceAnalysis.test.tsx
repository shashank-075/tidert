import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { TraceTabs } from "./TraceAnalysis";
import { buildTrace } from "@/lib/traces/tree";
import type { TraceSpan } from "@/lib/api/traces";

class RO { observe() {} unobserve() {} disconnect() {} }
(globalThis as unknown as { ResizeObserver: unknown }).ResizeObserver = RO;

const span = (id: string, parent: string | undefined, name: string, start: number, attributes: Record<string, unknown>): TraceSpan => ({ trace_id: "t1", span_id: id, parent_span_id: parent, service: "tide", name, start_ns: start * 1e6, end_ns: (start + 500) * 1e6, status_code: 0, is_error: false, cost_usd: 0, attributes });

describe("context tab legend", () => {
  it("never prints a stray 0 when the model's window is unknown", () => {
    const trace = buildTrace([
      span("a", undefined, "agent turn", 0, { "tide.agent_id": "support-agent", "tide.turn_id": "x" }),
      span("m", "a", "chat acme-large", 10, { "gen_ai.request.model": "acme-large", "gen_ai.usage.input_tokens": 1800, "gen_ai.usage.output_tokens": 60 }),
    ]);
    render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><TraceTabs trace={trace} prices={() => undefined} windows={() => 0} onFocus={vi.fn()} tab="context" onTab={vi.fn()} steps={null} selected={null} /></MemoryRouter></QueryClientProvider>);
    const legend = screen.getByText("Context sent on each model call").parentElement!;
    expect(legend.textContent).not.toMatch(/0$/);
  });
});
