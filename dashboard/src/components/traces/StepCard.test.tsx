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

  it("never shows a figure the provider did not send for a model with no public tokenizer", () => {
    open(modelCall({ "gateway.usage.estimated": true }));
    expect(screen.getByText("Tokens in").parentElement).toHaveTextContent("not measured");
    expect(screen.getByText("Tokens in").parentElement).not.toHaveTextContent("1,200");
    expect(screen.getByText("Tokens out").parentElement).toHaveTextContent("not measured");
  });

  it("says when the gateway counted the tokens with the model's tokenizer", () => {
    open(modelCall({ "gateway.usage.counted": true }));
    expect(screen.getByText("Tokens in").parentElement).toHaveTextContent("counted by the gateway: the provider sent no usage");
  });
});

describe("StepCard prompt parts", () => {
  it("shows what the prompt was made of, counted with the model's tokenizer", () => {
    open(modelCall({ "gateway.context": { measured: true, tokens: { instructions: 800, tools: 300, user: 40 }, framing: 60, tool_list: [{ name: "crm_search", tokens: 300 }] } }));
    expect(screen.getByText("What the prompt was made of")).toBeInTheDocument();
    expect(screen.getByText("Instructions").parentElement).toHaveTextContent("800");
    expect(screen.getByText("Framing added by the provider").parentElement).toHaveTextContent("60");
    expect(screen.getByText("crm_search")).toBeInTheDocument();
  });

  it("says when a model's tokens can only be counted by its provider", () => {
    open(modelCall({ "gateway.context": { measured: false, pieces: { user: 2, tools: 3 } } }));
    expect(screen.getByText(/Not measured/)).toHaveTextContent("3 tool definitions, 2 user messages");
  });
});
