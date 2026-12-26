import { describe, it, expect } from "vitest";
import { buildTrace, visibleRows, defaultOpen } from "./tree";
import type { TraceSpan } from "@/lib/api/traces";

const T = "4bf92f3577b34da6a3ce929d0e0e4736";
const ms = (n: number) => 1_000_000_000_000 + n * 1e6;
function span(id: string, parent: string | undefined, name: string, start: number, end: number, extra: Partial<TraceSpan> = {}): TraceSpan {
  return { trace_id: T, span_id: id, parent_span_id: parent, service: "tide", name, start_ns: ms(start), end_ns: ms(end), status_code: 0, is_error: false, cost_usd: 0, attributes: {}, ...extra };
}

const spans: TraceSpan[] = [
  span("root", undefined, "agent turn", 0, 10000, { attributes: { "tide.agent_id": "assistant", "tide.turn_id": "t1" } }),
  span("m1", "root", "chat anthropic/claude-sonnet-5.5", 100, 2000, { service: "gateway", cost_usd: 0.02, attributes: { "gen_ai.request.model": "anthropic/claude-sonnet-5.5", "gen_ai.usage.input_tokens": 18000, "gen_ai.usage.output_tokens": 300, "gateway.usage.cache_read_tokens": 16000 } }),
  span("spawn", "root", "tool agent_spawn.agent", 2100, 8000),
  span("w1", "root", "agent turn", 2120, 7000, { attributes: { "tide.agent_id": "mail_writer", "tide.turn_id": "t2" } }),
  span("w1m", "w1", "chat anthropic/claude-haiku-5.5", 2200, 3000, { service: "gateway", cost_usd: 0.001, attributes: { "gen_ai.request.model": "anthropic/claude-haiku-5.5", "gen_ai.usage.input_tokens": 17000, "gen_ai.usage.output_tokens": 500 } }),
  span("w1d1", "w1", "tool mcp.gmail_create_draft", 3100, 3500, { is_error: true, status_message: "Write this mail in English" }),
  span("w1d2", "w1", "tool mcp.gmail_create_draft", 4000, 4400),
  span("w2", "root", "agent turn", 2130, 6000, { attributes: { "tide.agent_id": "mail_writer", "tide.turn_id": "t3" } }),
  span("w2d", "w2", "tool mcp.gmail_create_draft", 3000, 3400, { is_error: true }),
];

describe("buildTrace", () => {
  const t = buildTrace(spans);

  it("puts each sub-agent under the delegation that started it, with its own calls and tools", () => {
    const root = t.roots[0];
    expect(root.kind).toBe("agent");
    expect(root.label).toBe("assistant");
    expect(root.detail).toBe("claude-sonnet-5.5");
    const spawn = root.children.find((c) => c.kind === "handoff")!;
    expect(spawn.children.map((c) => c.id)).toEqual(["w1", "w2"]);
    expect(t.steps.get("w1")!.detail).toBe("claude-haiku-5.5");
  });

  it("adds up cost through the tree and counts the trace", () => {
    expect(t.roots[0].total).toBeCloseTo(0.021);
    expect(t.cost).toBeCloseTo(0.021);
    expect(t.modelCalls).toBe(2);
    expect(t.toolCalls).toBe(4);
    expect(t.errors).toBe(2);
    expect(t.agents).toBe(3);
    expect(t.duration).toBe(10000);
    expect(t.steps.get("m1")!.cacheRead).toBe(16000);
  });

  it("marks a tool that succeeded after a refusal, and an agent that ended on a refusal", () => {
    expect(t.steps.get("w1d2")!.retry).toBe(true);
    expect(t.steps.get("w1")!.endedOnError).toBe(false);
    expect(t.steps.get("w2")!.endedOnError).toBe(true);
    expect(t.steps.get("w1d1")!.statusMessage).toBe("Write this mail in English");
  });

  it("opens what matters and filters to errors with their path", () => {
    const open = defaultOpen(t);
    expect(open.has("root")).toBe(true);
    expect(open.has("w2")).toBe(true);
    const errs = visibleRows(t, open, { errorsOnly: true }).map((r) => r.step.id);
    expect(errs).toEqual(["root", "spawn", "w1", "w1d1", "w2", "w2d"]);
    const q = visibleRows(t, new Set(), { query: "haiku" }).map((r) => r.step.id);
    expect(q).toContain("w1m");
  });
});

describe("tool errors", () => {
  it("reads the code and the message of a tool error, even when the runtime cut it short", async () => {
    const { parseToolError } = await import("./insights");
    expect(parseToolError('tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English"}}')).toEqual({ code: "invalid_input", message: "Write this mail in English" });
    expect(parseToolError('tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English: no thread or saved language is kno')).toEqual({ code: "invalid_input", message: "Write this mail in English: no thread or saved language is kno…" });
    expect(parseToolError("timeout after 30s")).toEqual({ code: "", message: "timeout after 30s" });
  });
});

describe("what the agent saw", () => {
  it("diffs the messages between two calls and finds a tool's arguments and result", async () => {
    const { diffMessages, readInput, readOutput, toolExchange } = await import("./content");
    const before = readInput(JSON.stringify({ messages: [{ role: "system", content: "rules" }, { role: "tool", tool_call_id: "c0", content: "x".repeat(12400) }] }))!.messages;
    const after = readInput(JSON.stringify({ messages: [{ role: "system", content: "rules" }, { role: "tool", tool_call_id: "c0", content: "x".repeat(275) }, { role: "tool", tool_call_id: "c1", content: "3 promoters found" }] }))!.messages;
    const d = diffMessages(before, after);
    expect(d.kept).toBe(1);
    expect(d.changes.map((c) => [c.kind, c.before, c.after])).toEqual([["changed", 12400, 275], ["added", 0, 17]]);
    const out = readOutput(JSON.stringify([{ message: { role: "assistant", tool_calls: [{ id: "c1", function: { name: "search_directory", arguments: "{\"q\":\"Lyon\"}" } }] } }]));
    expect(toolExchange(out, after, "c1", "mcp.search_directory")).toEqual({ args: "{\"q\":\"Lyon\"}", result: "3 promoters found" });
    expect(toolExchange(out, after, "", "mcp.search_directory")).toEqual({ args: "{\"q\":\"Lyon\"}", result: "3 promoters found" });
  });
});

describe("detectors", () => {
  it("does not call an agent's first cache write churn, but flags the calls after it", async () => {
    const { detect } = await import("./insights");
    const base = { trace_id: "t", service: "gateway", status_code: 0, is_error: false, cost_usd: 0.01 };
    const call = (id: string, parent: string, start: number, write: number) => ({
      ...base, span_id: id, parent_span_id: parent, name: "chat m", start_ns: start * 1e6, end_ns: (start + 10) * 1e6,
      attributes: { "gen_ai.request.model": "m", "gen_ai.usage.input_tokens": 10000, "gateway.usage.cache_write_tokens": write },
    });
    const turn = (id: string) => ({ ...base, span_id: id, name: "agent turn", start_ns: 0, end_ns: 1e9, attributes: { "tide.agent_id": id, "tide.turn_id": id } });
    const firstOnly = buildTrace([turn("a"), call("a1", "a", 1, 9000), turn("b"), call("b1", "b", 2, 9000), turn("c"), call("c1", "c", 3, 9000)]);
    expect(detect(firstOnly).some((i) => i.title.startsWith("Cache rewritten"))).toBe(false);
    const churn = buildTrace([turn("a"), call("a1", "a", 1, 9000), call("a2", "a", 20, 9000), call("a3", "a", 40, 9000), call("a4", "a", 60, 9000)]);
    expect(detect(churn).find((i) => i.title.startsWith("Cache rewritten"))?.title).toBe("Cache rewritten on 3 calls");
  });
});

describe("answers cut at the token limit", () => {
  it("flags a model call that stopped on max_tokens", async () => {
    const { detect } = await import("./insights");
    const base = { trace_id: "t", status_code: 0, is_error: false, cost_usd: 0.01 };
    const t = buildTrace([
      { ...base, span_id: "a", service: "tide", name: "agent turn", start_ns: 0, end_ns: 1e9, attributes: { "tide.agent_id": "assistant", "tide.turn_id": "a" } },
      { ...base, span_id: "c", parent_span_id: "a", service: "gateway", name: "chat m", start_ns: 1e6, end_ns: 2e6, attributes: { "gen_ai.request.model": "m", "gen_ai.response.finish_reasons": "length" } },
    ]);
    expect(detect(t).find((i) => i.title.startsWith("Answer cut"))?.stepId).toBe("c");
  });
});

describe("context work after a turn", () => {
  it("is folded into the turn as events, without stretching the trace", () => {
    const base = { trace_id: "t", service: "tide", status_code: 0, is_error: false, cost_usd: 0 };
    const t = buildTrace([
      { ...base, span_id: "turn", name: "agent turn", start_ns: 0, end_ns: 2e9, attributes: { "tide.agent_id": "assistant", "tide.turn_id": "t1" } },
      { ...base, span_id: "after", parent_span_id: "turn", name: "summary prepared", start_ns: 9e9, end_ns: 9e9, attributes: {}, events: [{ name: "summary prepared", time_ns: 9e9, attributes: { "tide.summary.input_tokens": 90000 } }] },
    ]);
    expect(t.steps.size).toBe(1);
    expect(t.duration).toBe(2000);
    expect(t.roots[0].events.map((e) => [e.name, e.at])).toEqual([["summary prepared", 9000]]);
  });
});

describe("context growth", () => {
  it("follows each agent's own context from the provider's input counts, credits a lone tool with the growth, and shows a shrink", async () => {
    const { contextGrowth, contextAt } = await import("./context");
    const base = { trace_id: "t", status_code: 0, is_error: false, cost_usd: 0 };
    const turn = (id: string, agent: string, a: number, b: number, parent?: string) => ({ ...base, span_id: id, parent_span_id: parent, service: "tide", name: "agent turn", start_ns: a * 1e6, end_ns: b * 1e6, attributes: { "tide.agent_id": agent, "tide.turn_id": id } });
    const call = (id: string, parent: string, a: number, input: number, output: number) => ({ ...base, span_id: id, parent_span_id: parent, service: "gateway", name: "chat m", start_ns: a * 1e6, end_ns: (a + 5) * 1e6, attributes: { "gen_ai.request.model": "m", "gen_ai.usage.input_tokens": input, "gen_ai.usage.output_tokens": output } });
    const tool = (id: string, parent: string, a: number) => ({ ...base, span_id: id, parent_span_id: parent, service: "tide", name: "tool search_directory", start_ns: a * 1e6, end_ns: (a + 2) * 1e6, attributes: {} });
    const t = buildTrace([
      turn("lead", "assistant", 0, 100),
      call("c1", "lead", 1, 20000, 500), tool("t1", "lead", 10), call("c2", "lead", 20, 26500, 300), call("c3", "lead", 40, 9000, 200),
      turn("w1", "mail_writer", 30, 60, "lead"), call("w1a", "w1", 31, 15000, 100), tool("w1t", "w1", 40), call("w1b", "w1", 50, 18100, 100),
      turn("w2", "mail_writer", 32, 60, "lead"), call("w2a", "w2", 33, 15000, 100),
    ]);
    const g = contextGrowth(t);
    expect(g.agents.map((a) => a.label)).toEqual(["assistant", "mail_writer #1", "mail_writer #2"]);
    expect(g.byTool.get("t1")).toMatchObject({ added: 6500, measured: true, before: 20000, after: 26500, group: 1 });
    expect(g.byTool.get("w1t")?.added).toBe(3100);
    expect(g.byModel.get("c3")?.added).toBe(-17500);
    expect(contextAt(g.agents[1], 45)?.tokens).toBe(15000);
    expect(contextAt(g.agents[0], 0)).toBeNull();
  });
});

describe("why a step failed", () => {
  it("reads a tool's code, message and fix, a provider's refusal, and says when nothing was recorded", async () => {
    const { explainFailure, failedUnder } = await import("./failures");
    const base = { trace_id: "t", status_code: 0, cost_usd: 0 };
    const draftError = 'tool=mcp.gmail_create_draft: {"status":"error","error":{"code":"invalid_input","message":"Write this mail in English: no thread or saved language is known","fix":"Rewrite the subject and the body in English, then call the same tool again."}}';
    const t = buildTrace([
      { ...base, span_id: "a", service: "tide", name: "agent turn", start_ns: 0, end_ns: 9e9, is_error: false, attributes: { "tide.agent_id": "writer", "tide.turn_id": "a" } },
      { ...base, span_id: "c", parent_span_id: "a", service: "gateway", name: "chat m", start_ns: 1e9, end_ns: 2e9, is_error: true, status_message: "upstream_error: rate_limit", attributes: { "gen_ai.request.model": "m", "error.type": "upstream_error", "gateway.error.code": "rate_limit", "gateway.error.upstream_status": 429, "gateway.error.detail": "Rate limit reached: 40,000 input tokens per minute" } },
      { ...base, span_id: "d", parent_span_id: "a", service: "tide", name: "tool mcp.gmail_create_draft", start_ns: 3e9, end_ns: 4e9, is_error: true, status_message: draftError.slice(0, 120), attributes: { "tide.tool.error": draftError } },
      { ...base, span_id: "x", parent_span_id: "a", service: "tide", name: "tool mcp.find_deal", start_ns: 5e9, end_ns: 6e9, is_error: true, attributes: {} },
    ]);
    const draft = explainFailure(t.steps.get("d")!)!;
    expect(draft).toMatchObject({ source: "tool", code: "invalid_input", message: "Write this mail in English: no thread or saved language is known", fix: "Rewrite the subject and the body in English, then call the same tool again." });
    expect(explainFailure(t.steps.get("c")!)).toMatchObject({ source: "model", code: "rate_limit", upstreamStatus: 429, message: "Rate limit reached: 40,000 input tokens per minute" });
    expect(explainFailure(t.steps.get("x")!)?.message).toMatch(/No reason was recorded/);
    expect(failedUnder(t.steps.get("a")!).map((s) => s.id)).toEqual(["c", "d", "x"]);
  });
});

describe("why a step failed, the quiet cases", () => {
  it("names a tool that reported success with an error inside, and an interrupted turn", async () => {
    const { explainFailure } = await import("./failures");
    const base = { trace_id: "t", status_code: 0, cost_usd: 0 };
    const t = buildTrace([
      { ...base, span_id: "a", service: "tide", name: "agent turn", start_ns: 0, end_ns: 9e9, is_error: false, attributes: { "tide.agent_id": "writer", "tide.turn_id": "a", "tide.turn.interrupted_by": "the user stopped it" }, events: [{ name: "turn.interrupted", time_ns: 9e9, attributes: { reason: "the user stopped it", phase: "calling the model" } }] },
      { ...base, span_id: "d", parent_span_id: "a", service: "tide", name: "tool find_deal", start_ns: 1e9, end_ns: 2e9, is_error: true, status_message: '{"status":"error","error":{"code":"not_found","message":"No deal matches G03"}}', attributes: { "tide.tool.error": '{"status":"error","error":{"code":"not_found","message":"No deal matches G03"}}', "tide.tool.error_in_result": true } },
    ]);
    expect(explainFailure(t.steps.get("d")!)).toMatchObject({ source: "tool_result", code: "not_found", message: "No deal matches G03" });
    expect(explainFailure(t.steps.get("a")!)).toMatchObject({ source: "interrupted", message: "the user stopped it (while calling the model)" });
  });
});

describe("context added by tools that run together", () => {
  it("counts tools that ran together only as a group, never with a guessed size of their own", async () => {
    const { contextGrowth } = await import("./context");
    const base = { trace_id: "t", status_code: 0, is_error: false, cost_usd: 0 };
    const t = buildTrace([
      { ...base, span_id: "a", service: "tide", name: "agent turn", start_ns: 0, end_ns: 1e9, attributes: { "tide.agent_id": "assistant", "tide.turn_id": "a" } },
      { ...base, span_id: "c1", parent_span_id: "a", service: "gateway", name: "chat m", start_ns: 1e6, end_ns: 2e6, attributes: { "gen_ai.request.model": "m", "gen_ai.usage.input_tokens": 10000, "gen_ai.usage.output_tokens": 500 } },
      { ...base, span_id: "s1", parent_span_id: "a", service: "tide", name: "tool search_directory", start_ns: 3e6, end_ns: 4e6, attributes: { "runtime.tool.result_tokens": 1200 } },
      { ...base, span_id: "s2", parent_span_id: "a", service: "tide", name: "tool search_directory", start_ns: 3e6, end_ns: 5e6, attributes: {} },
      { ...base, span_id: "c2", parent_span_id: "a", service: "gateway", name: "chat m", start_ns: 6e6, end_ns: 7e6, attributes: { "gen_ai.request.model": "m", "gen_ai.usage.input_tokens": 13000, "gen_ai.usage.output_tokens": 100 } },
    ]);
    const g = contextGrowth(t);
    expect(g.byTool.get("s1")).toMatchObject({ added: 0, measured: false, group: 2, groupAdded: 3000, before: 10000, after: 13000 });
    expect(g.byTool.get("s2")).toMatchObject({ added: 0, measured: false, group: 2, groupAdded: 3000 });
    expect([g.byTool.get("s1")?.lastOfGroup, g.byTool.get("s2")?.lastOfGroup]).toEqual([false, true]);
  });
});


describe("A tool's arguments in the model's answer", () => {
  it("are found under another spelling of the tool's name and inside a call that runs another tool", async () => {
    const { toolExchange, argsPreview } = await import("./content");
    const direct = [{ role: "assistant", text: "", calls: [{ id: "c1", name: "mcp__find_deal", args: '{"venue":"Blitz"}' }] }];
    expect(toolExchange(direct, null, "", "mcp.find_deal").args).toBe('{"venue":"Blitz"}');
    const viaRunner = [{ role: "assistant", text: "", calls: [{ id: "c2", name: "context_builder__execute_tool", args: JSON.stringify({ name: "mcp_crm__find_deal", params: { venue: "Club Space" } }) }] }];
    expect(toolExchange(viaRunner, null, "", "mcp_crm.find_deal").args).toBe('{"venue":"Club Space"}');
    expect(toolExchange(viaRunner, null, "", "mcp_crm.gmail_send").args).toBeUndefined();
    expect(argsPreview('{"to":"a@b.c","cc":["x@y.z"]}')).toBe('to: "a@b.c", cc: ["x@y.z"]');
  });
});

describe("a tool's schema", () => {
  it("finds the tool the model was offered, checks the arguments against it and reads the result's structure", async () => {
    const { readToolDefs, findToolDef, validateArgs, fieldsOf, shapeOf } = await import("./schema");
    const input = JSON.stringify({
      messages: [],
      tools: [{ type: "function", function: { name: "mcp_crm_search_directory", description: "Find promoters", parameters: {
        type: "object", required: ["query", "kind"], additionalProperties: false,
        properties: { query: { type: "string", description: "What to look for" }, kind: { type: "string", enum: ["promoter", "venue"] }, limit: { type: "integer", minimum: 1, maximum: 50 }, filters: { type: "object", properties: { city: { type: "string" } } } },
      } } }],
    });
    const def = findToolDef(readToolDefs(input), "mcp_crm.search_directory")!;
    expect(def.description).toBe("Find promoters");
    expect(fieldsOf(def.parameters).map((f) => [f.path, f.type, f.required])).toEqual([["query", "string", true], ["kind", "enum", true], ["limit", "integer", false], ["filters", "object", false], ["filters.city", "string", false]]);
    expect(validateArgs('{"query":"Lyon","kind":"promoter","limit":10}', def.parameters)).toEqual([]);
    expect(validateArgs('{"query":3,"kind":"club","limit":90,"town":"Lyon"}', def.parameters).map((i) => [i.path, i.kind])).toEqual([["query", "type"], ["kind", "enum"], ["limit", "range"], ["town", "unknown"]]);
    expect(validateArgs('{"kind":"venue"}', def.parameters).map((i) => i.kind)).toEqual(["missing"]);
    expect(validateArgs("{not json", def.parameters)[0].kind).toBe("unparsable");
    expect(shapeOf('{"results":[{"name":"Le Sucre","email":null}],"total":1}')?.map((f) => [f.path, f.type, f.sample])).toEqual([["results", "array of 1", ""], ["results[].name", "string", '"Le Sucre"'], ["results[].email", "null", "null"], ["total", "integer", "1"]]);
  });
});

describe("agent colours", () => {
  it("gives the first agent of a trace the first colour and never one agent's colour to another", () => {
    const t = buildTrace(spans);
    expect(t.colors.get("assistant")).toBe("hsl(var(--agent-1))");
    expect(t.colors.get("mail_writer")).toBe("hsl(var(--agent-2))");
    const named = buildTrace([span("a", undefined, "agent turn", 0, 10, { attributes: { "tide.agent_id": "support-agent", "tide.turn_id": "x" } })]);
    expect(named.colors.get("support-agent")).toBe("hsl(var(--agent-1))");
  });
});

describe("compaction", () => {
  it("shows a compaction as its own step, from its start to its end, with the tokens before and after", () => {
    const t = buildTrace([
      span("a", undefined, "agent turn", 0, 5000, { attributes: { "tide.agent_id": "support-agent", "tide.turn_id": "x" } }),
      span("c1", "a", "context compacting", 1000, 1000, { attributes: { "tide.compact.tokens_before": 3410 } }),
      span("c2", "a", "context compacted", 1900, 1900, { attributes: { "tide.compact.tokens_before": 3410, "tide.compact.tokens_after": 1240 } }),
    ]);
    const c = t.steps.get("c2")!;
    expect(c.label).toBe("Compaction");
    expect(c.detail).toBe("3.4k → 1.2k");
    expect(c.start).toBe(1000);
    expect(t.steps.has("c1")).toBe(false);
    expect(t.steps.get("a")!.events.some((e) => e.name === "context compacted")).toBe(true);
  });
});
