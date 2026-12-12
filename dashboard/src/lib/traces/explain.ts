import type { SessionAnalysis as Analysis, SessionSignal } from "@/lib/api/usage";
import { tok, usd } from "./format";

const pct = (v: number) => `${Math.round(v * 100)}%`;
const n = (v: number | string | undefined) => (typeof v === "number" ? v : Number(v ?? 0));

export type Explained = { tone: "bad" | "warn" | "info" | "good"; title: string; body: string; fix?: string; trace?: string };

export function explain(s: SessionSignal, a: Analysis): Explained | null {
  const v = s.values;
  switch (s.kind) {
    case "background_cost":
      return {
        tone: "bad",
        title: `Background calls cost ${usd(n(v.cost_usd))}, ${pct(n(v.share))} of the session`,
        body:
          `${n(v.calls)} calls the agent made for itself, mostly summaries prepared ahead so that a compaction is instant.` +
          (n(v.window_tokens) > 0
            ? ` The context peaked at ${tok(n(v.peak_prompt_tokens))} tokens, ${pct(n(v.peak_share))} of the model's window.`
            : ""),
        fix: "prepare the summary only when the context nears the compaction threshold.",
      };
    case "background_cache_low":
      return {
        tone: "bad",
        title: `Background calls barely use the cache (${pct(n(v.cache_ratio))})`,
        body: `${tok(n(v.prompt_tokens))} input tokens paid close to full price: each summary resends the history in a shape the cache has not seen.`,
        fix: "summarise from the cached prefix, or only the messages that are new.",
      };
    case "background_output_heavy":
      return {
        tone: "warn",
        title: `Background calls write more than the answers`,
        body: `${tok(n(v.background_completion_tokens))} output tokens in background calls against ${tok(n(v.answer_completion_tokens))} in every answer. Output is the most expensive token.`,
        fix: "cap the summary size in the agent's configuration.",
      };
    case "context_near_window":
      return {
        tone: "bad",
        title: `The context reached ${pct(n(v.peak_share))} of the model's window`,
        body: `${tok(n(v.peak_prompt_tokens))} tokens of ${tok(n(v.window_tokens))}. Close to the window, every call is expensive and compactions start.`,
        fix: "open the heaviest message's trace to see which tool results fill the context.",
      };
    case "heaviest_turn":
      return {
        tone: "info",
        title: `Message ${n(v.index)} is the most expensive: ${usd(n(v.cost_usd))}`,
        body: `${n(v.calls)} model calls, context up to ${tok(n(v.peak_prompt_tokens))} tokens.`,
        fix: "open its trace to see what made it grow.",
        trace: String(v.trace_id ?? ""),
      };
    case "cache_working":
      return { tone: "good", title: `The cache works: ${pct(n(v.cache_ratio))} of the answers' input is read back`, body: "The fixed instructions and the history come from the cache on each call." };
    case "compaction_freed_nothing":
      return {
        tone: "bad",
        title: `${n(v.count)} compaction${n(v.count) > 1 ? "s" : ""} freed nothing`,
        body: `Of ${n(v.compactions)} compactions, ${n(v.count)} removed no message: the context stayed as full and every following call stayed as expensive.`,
        fix: "open the marked message's trace: the compaction marker shows the context before and after.",
      };
    case "compactions_frequent":
      return {
        tone: "bad",
        title: `${n(v.compactions)} compactions in ${n(v.turns)} messages`,
        body: "The context fills up again soon after each compaction: each one frees too little, or a tool keeps returning large results.",
        fix: "compact further below the limit, and keep large tool results out of the history.",
      };
    case "summaries_every_turn":
      return {
        tone: "warn",
        title: `A summary was prepared after ${pct(n(v.summaries) / Math.max(1, n(v.turns)))} of the messages`,
        body: `${n(v.summaries)} summaries for ${n(v.turns)} messages: each one rereads the conversation and costs a model call, even when no compaction follows.`,
        fix: "prepare the summary only when the context nears the compaction threshold.",
      };
    case "cache_low":
      return {
        tone: "bad",
        title: `The answers barely use the cache (${pct(n(v.cache_ratio))})`,
        body: `Across ${n(v.calls)} calls most of the input is paid at full price.`,
        fix: "check that the system prompt and tools come first and do not change between calls.",
      };
  }
  void a;
  return null;
}

