import type { Step, Trace } from "./tree";

export type ContextPoint = { stepId: string; at: number; tokens: number; added: number; tools: string[] };
export type AgentContext = { agentId: string; label: string; model: string; points: ContextPoint[] };
export type ContextGrowth = {
  agents: AgentContext[];
  byModel: Map<string, ContextPoint>;
  byTool: Map<string, number>;
};

/**
 * How each agent's context grew, from the context its model calls received:
 * between two calls of the same agent, the growth minus the previous answer is
 * what the tools in between added. A sub-agent has its own context, so each
 * agent turn is followed on its own.
 */
export function contextGrowth(t: Trace): ContextGrowth {
  const agents: AgentContext[] = [];
  const byModel = new Map<string, ContextPoint>();
  const byTool = new Map<string, number>();
  const turns = [...t.steps.values()].filter((s) => s.kind === "agent").sort((a, b) => a.start - b.start);
  const seen = new Map<string, number>();
  for (const turn of turns) {
    const calls = turn.children.filter((c) => c.kind === "model").sort((a, b) => a.start - b.start);
    if (!calls.length) continue;
    const n = (seen.get(turn.label) ?? 0) + 1;
    seen.set(turn.label, n);
    const sameName = turns.filter((x) => x.label === turn.label).length;
    const ctx: AgentContext = { agentId: turn.id, label: sameName > 1 ? `${turn.label} #${n}` : turn.label, model: calls[0].detail, points: [] };
    let prev: Step | null = null;
    for (const call of calls) {
      const tools = prev ? turn.children.filter((c) => (c.kind === "tool" || c.kind === "handoff") && c.start >= prev!.start && c.start < call.start) : [];
      const added = prev ? call.tokensIn - prev.tokensIn - prev.tokensOut : 0;
      const point: ContextPoint = { stepId: call.id, at: call.start, tokens: call.tokensIn, added, tools: tools.map((x) => x.id) };
      ctx.points.push(point);
      byModel.set(call.id, point);
      if (tools.length === 1 && added > 0) byTool.set(tools[0].id, added);
      prev = call;
    }
    agents.push(ctx);
  }
  return { agents, byModel, byTool };
}

/** The agent's context at a moment of the replay: the last call it had sent by then. */
export function contextAt(a: AgentContext, now: number): ContextPoint | null {
  let last: ContextPoint | null = null;
  for (const p of a.points) if (p.at <= now) last = p;
  return last;
}
