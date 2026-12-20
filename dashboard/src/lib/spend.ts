export function usd(v: number): string {
  if (v >= 100) return `$${v.toFixed(0)}`;
  if (v >= 1) return `$${v.toFixed(2)}`;
  return `$${v.toFixed(4)}`;
}

export function count(v: number): string {
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 10_000) return `${(v / 1000).toFixed(0)}k`;
  if (v >= 1000) return `${(v / 1000).toFixed(1)}k`;
  return String(Math.round(v));
}

/**
 * A token total split as the gateway counts it: what the models read (the cached part included, read or written) and
 * what they wrote. Input and output add up to tokens_total.
 */
export function tokenParts(t: { tokens_input?: number; tokens_output?: number; cache_read_tokens?: number; estimated_requests?: number }): string | undefined {
  if (t.tokens_input === undefined) return undefined;
  const cached = t.cache_read_tokens ? ` (${count(t.cache_read_tokens)} from cache)` : "";
  const n = t.estimated_requests ?? 0;
  const estimated = n ? ` · includes ${count(n)} ${n === 1 ? "request" : "requests"} not measured: the provider sent no usage and the model has no public tokenizer` : "";
  return `${count(t.tokens_input)} in${cached} · ${count(t.tokens_output ?? 0)} out${estimated}`;
}

/**
 * Adaptive cost formatter for the month-to-date stat card.
 *
 * Old behaviour was ``toFixed(2)`` which hid sub-cent values entirely
 * (a $0.0042 month-to-date showed as "$0.00"). Gateway tracks cost at
 * 6-8 decimal precision, so we scale the display:
 *
 *   $ >= 100      -> 2 decimals ("$1,234.56")  - readable totals
 *   $ >= 1        -> 4 decimals ("$3.4521")    - mid-tier visibility
 *   $ <  1        -> 6 decimals ("$0.004321")  - free-tier / debug
 */
export function formatCostMTD(n: number): string {
  if (n >= 100) return n.toFixed(2);
  if (n >= 1) return n.toFixed(4);
  return n.toFixed(6);
}
