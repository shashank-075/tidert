/** Which way a number should move: up for what we want more of, down for errors or cost, neutral for volume. */
export type Better = "up" | "down" | "neutral";

/** What a number did since the previous period, as a card reads it. */
export type Change =
  /** The previous period has no data: before the history the gateway keeps, or still loading. */
  | { kind: "unknown"; reason: "no-history" | "loading" }
  /** Too few events behind the numbers to say anything. */
  | { kind: "few" }
  /** From nothing to something. */
  | { kind: "new"; tone: Tone }
  | { kind: "same" }
  | { kind: "change"; up: boolean; text: string; tone: Tone };

export type Tone = "good" | "bad" | "neutral";

export type CompareOptions = {
  better: Better;
  /** A share between 0 and 1: compared in percentage points, not in percent of itself. */
  rate?: boolean;
  /** How many events stand behind the smaller of the two numbers; below minSample nothing is concluded. */
  sample?: number;
  minSample?: number;
};

function toneOf(up: boolean, better: Better): Tone {
  if (better === "neutral") return "neutral";
  return up === (better === "up") ? "good" : "bad";
}

/**
 * How now compares with before. A share moves in points (13% against 24% is −11 pts); any other number in percent of
 * its previous value. Below minSample events (default 10), or with no previous value, it concludes nothing.
 */
export function compare(now: number | null | undefined, before: number | null | undefined, o: CompareOptions): Change {
  if (now === null || now === undefined) return { kind: "unknown", reason: "loading" };
  if (before === null || before === undefined) return { kind: "unknown", reason: "no-history" };
  if (o.sample !== undefined && o.sample < (o.minSample ?? 10)) return { kind: "few" };
  if (o.rate) {
    const points = (now - before) * 100;
    if (Math.abs(points) < 0.5) return { kind: "same" };
    const up = points > 0;
    return { kind: "change", up, text: `${up ? "+" : "−"}${Math.abs(points) >= 10 ? Math.round(Math.abs(points)) : Math.abs(points).toFixed(1)} pts`, tone: toneOf(up, o.better) };
  }
  if (before === 0) return now === 0 ? { kind: "same" } : { kind: "new", tone: toneOf(true, o.better) };
  const ratio = (now - before) / Math.abs(before);
  if (Math.abs(ratio) < 0.005) return { kind: "same" };
  const up = ratio > 0;
  const pct = Math.abs(ratio) * 100;
  const shown = pct >= 1000 ? `×${(now / before).toFixed(0)}` : `${up ? "+" : "−"}${pct >= 10 ? Math.round(pct) : pct.toFixed(1)}%`;
  return { kind: "change", up, text: shown, tone: toneOf(up, o.better) };
}

/** compare() for a card: the change and the previous value as text, ready for DeltaLine. */
export function delta(now: number | null | undefined, before: number | null | undefined, o: CompareOptions & { format?: (n: number) => string }) {
  return { change: compare(now, before, o), before: before === null || before === undefined ? undefined : (o.format ?? ((n: number) => n.toLocaleString()))(before) };
}
