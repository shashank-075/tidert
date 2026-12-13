import { attr, type Step, type Trace } from "./tree";

export type ContextPoint = { stepId: string; at: number; tokens: number; added: number; tools: string[] };
export type AgentContext = { agentId: string; label: string; model: string; points: ContextPoint[] };
export type ToolContext = { added: number; measured: boolean; before: number; after: number; group: number; groupAdded: number; call: string; lastOfGroup: boolean };
export type ContextGrowth = {
  agents: AgentContext[];
  byModel: Map<string, ContextPoint>;
  byTool: Map<string, ToolContext>;
};

function resultTokens(s: Step): number | null {
  const v = Number(attr(s.attributes, "tool.result_tokens"));
  return Number.isFinite(v) && v > 0 ? v : null;
}

/**
 * How each agent's context grew, from the context its model calls received:
 * between two calls of the same agent, the growth minus the previous answer is
 * what the tools in between added. A sub-agent has its own context, so each
 * agent turn is followed on its own.
 */
export function contextGrowth(t: Trace): ContextGrowth {
  const agents: AgentContext[] = [];
  const byModel = new Map<string, ContextPoint>();
  const byTool = new Map<string, ToolContext>();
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
      if (prev) {
        const before = prev.tokensIn + prev.tokensOut;
        const last = tools.reduce((a, b) => (b.end > a.end ? b : a), tools[0]);
        for (const tool of tools) {
          const own = resultTokens(tool);
          const alone = tools.length === 1 ? Math.max(added, 0) : null;
          byTool.set(tool.id, { added: own ?? alone ?? 0, measured: own != null || alone != null, before, after: call.tokensIn, group: tools.length, groupAdded: added, call: call.id, lastOfGroup: tool === last });
        }
      }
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
