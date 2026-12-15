import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { StepCard } from "./StepCard";
import { buildTrace } from "@/lib/traces/tree";
import type { TraceSpan } from "@/lib/api/traces";

function modelCall(attributes: Record<string, unknown>): TraceSpan {
  return {
    trace_id: "t1", span_id: "c1", service: "gateway", name: "chat m1", start_ns: 0, end_ns: 2e9, status_code: 0, is_error: false, cost_usd: 0.01,
    attributes: { "gen_ai.request.model": "m1", "gen_ai.usage.input_tokens": 1200, "gen_ai.usage.output_tokens": 80, ...attributes },
  };
}

function open(span: TraceSpan) {
  const trace = buildTrace([span]);
  const step = trace.steps.get("c1")!;
  render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><StepCard step={step} trace={trace} color="#7c8cff" anchor={{ left: 0, top: 0, bottom: 10, right: 10, width: 10, height: 10, x: 0, y: 0, toJSON: () => ({}) } as DOMRect} running={false} onClose={vi.fn()} /></MemoryRouter></QueryClientProvider>);
}

describe("StepCard tokens", () => {
  it("shows the provider's count as is", () => {
    open(modelCall({}));
    expect(screen.getByText("Tokens in").parentElement).not.toHaveTextContent("estimated");
  });

  it("says when the tokens are the gateway's estimate", () => {
    open(modelCall({ "gateway.usage.estimated": true }));
    expect(screen.getByText("Tokens in").parentElement).toHaveTextContent("estimated: the provider sent no usage");
    expect(screen.getByText("Tokens out").parentElement).toHaveTextContent("estimated: the provider sent no usage");
  });
});
