import { useMemo } from "react";
import { useSearchParams } from "react-router-dom";

/**
 * The period a statistics request covers: a number of days back from now, a number of hours back from now, or an
 * interval. Every statistics hook takes one, so a page asks the same question for the period shown and for the one
 * before it.
 */
export type Span = number | { hours: number } | { from: string; to: string };

const HOUR = 3_600_000;

/** The query string a span asks the gateway with. */
export function spanQuery(span: Span): string {
  if (typeof span === "number") return `days=${span}`;
  if ("hours" in span) return `hours=${span.hours}`;
  return `from=${encodeURIComponent(span.from)}&to=${encodeURIComponent(span.to)}`;
}

/** For the traces endpoints, a bare number counts hours. */
export function traceSpan(when: number | Span): Span {
  return typeof when === "number" ? { hours: when } : when;
}

/** A stable cache key for a span. */
export function spanKey(span: Span): string {
  return spanQuery(span);
}

export type PresetId = "1h" | "24h" | "7d" | "30d" | "90d" | "1y" | "all";

export const PRESETS: { id: PresetId; label: string; hours: number }[] = [
  { id: "1h", label: "1 h", hours: 1 },
  { id: "24h", label: "24 h", hours: 24 },
  { id: "7d", label: "7 days", hours: 7 * 24 },
  { id: "30d", label: "30 days", hours: 30 * 24 },
  { id: "90d", label: "90 days", hours: 90 * 24 },
  { id: "1y", label: "1 year", hours: 365 * 24 },
  { id: "all", label: "All time", hours: 3650 * 24 },
];

/** A period the person picked, with the one of the same length just before it. */
export type Period = {
  /** The preset, or "custom" for an interval. */
  id: PresetId | "custom";
  from: Date;
  to: Date;
  hours: number;
  /** Whole days, at least 1: the points of a daily chart. */
  days: number;
  /** What the gateway is asked for this period. */
  span: Span;
  /** The period of the same length just before. */
  previous: { from: Date; to: Date; span: Span };
  /** "last 7 days", "1 Dec – 7 Dec". */
  label: string;
  /** "the 7 days before", "24 Nov – 30 Nov". */
  previousLabel: string;
  /** Whether the cards compare with the previous period. */
  compare: boolean;
};

const STORE_KEY = "tide.period";

function dayLabel(d: Date): string {
  return d.toLocaleDateString([], { day: "numeric", month: "short" });
}

function rangeLabel(from: Date, to: Date): string {
  const last = new Date(to.getTime() - 1);
  return from.toDateString() === last.toDateString() ? dayLabel(from) : `${dayLabel(from)} – ${dayLabel(last)}`;
}

function isoDay(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

/** The local day a YYYY-MM-DD names, at midnight. */
function parseDay(s: string | null): Date | null {
  if (!s || !/^\d{4}-\d{2}-\d{2}$/.test(s)) return null;
  const [y, m, d] = s.split("-").map(Number);
  const out = new Date(y, m - 1, d);
  return Number.isNaN(out.getTime()) ? null : out;
}

function interval(from: Date, to: Date): Span {
  return { from: from.toISOString(), to: to.toISOString() };
}

/**
 * The period of a page from its URL (period=7d, or from=2026-12-01&to=2026-12-07, the to day included), else the last
 * one picked on any page, else the page's default. now is rounded to the minute so the queries stay cached between
 * renders.
 */
export function periodOf(params: URLSearchParams, fallback: PresetId, now: Date, remembered?: string | null): Period {
  const compare = params.get("compare") !== "off";
  const from = parseDay(params.get("from"));
  const toDay = parseDay(params.get("to"));
  if (from && (toDay || params.get("to") === null)) {
    const to = toDay ? new Date(toDay.getFullYear(), toDay.getMonth(), toDay.getDate() + 1) : now;
    if (from < to) {
      const length = to.getTime() - from.getTime();
      const prevFrom = new Date(from.getTime() - length);
      return {
        id: "custom",
        from,
        to,
        hours: Math.ceil(length / HOUR),
        days: Math.max(1, Math.round(length / (24 * HOUR))),
        span: interval(from, to),
        previous: { from: prevFrom, to: from, span: interval(prevFrom, from) },
        label: rangeLabel(from, to),
        previousLabel: rangeLabel(prevFrom, from),
        compare,
      };
    }
  }
  const legacyHours = Number(params.get("hours"));
  const byHours = legacyHours > 0 ? PRESETS.find((p) => p.hours === legacyHours)?.id : undefined;
  const wanted = params.get("period") ?? byHours ?? remembered ?? fallback;
  const preset = PRESETS.find((p) => p.id === wanted) ?? PRESETS.find((p) => p.id === fallback)!;
  const start = new Date(now.getTime() - preset.hours * HOUR);
  const prevFrom = new Date(start.getTime() - preset.hours * HOUR);
  const days = Math.max(1, Math.round(preset.hours / 24));
  return {
    id: preset.id,
    from: start,
    to: now,
    hours: preset.hours,
    days,
    span: { hours: preset.hours },
    previous: { from: prevFrom, to: start, span: interval(prevFrom, start) },
    label: preset.id === "all" ? "all time" : `last ${preset.label}`,
    previousLabel: preset.id === "all" ? "" : `the ${preset.label} before`,
    compare: compare && preset.id !== "all",
  };
}

/**
 * Whether the period before this one is still in the history a store keeps (keptFromNs, nanoseconds; 0 or absent:
 * kept forever). When it is not, a comparison would read a gap as a fall to zero.
 */
export function previousKept(period: Period, keptFromNs?: number): boolean {
  return !keptFromNs || period.previous.from.getTime() * 1e6 >= keptFromNs;
}

/** The URL parameters that name a period, for a link that keeps it. */
export function periodParams(period: Period): string {
  if (period.id !== "custom") return `period=${period.id}`;
  const last = new Date(period.to.getTime() - 1);
  return `from=${isoDay(period.from)}&to=${isoDay(last)}`;
}

function remembered(): string | null {
  try {
    return localStorage.getItem(STORE_KEY);
  } catch {
    return null;
  }
}

/**
 * The page's period and the way to change it. The choice lives in the URL, so a link keeps it, and the last preset
 * picked becomes the default of every page.
 */
export function usePeriod(fallback: PresetId = "7d") {
  const [params, setParams] = useSearchParams();
  const minute = Math.floor(Date.now() / 60_000);
  const period = useMemo(() => periodOf(params, fallback, new Date(minute * 60_000), remembered()), [params, fallback, minute]);
  const update = (change: (next: URLSearchParams) => void) => {
    const next = new URLSearchParams(params);
    change(next);
    setParams(next, { replace: true });
  };
  return {
    period,
    setPreset: (id: PresetId) => {
      try {
        localStorage.setItem(STORE_KEY, id);
      } catch {
        /* storage off: the URL still holds the choice */
      }
      update((n) => {
        n.set("period", id);
        n.delete("from");
        n.delete("to");
        n.delete("hours");
      });
    },
    setRange: (from: Date, to: Date) =>
      update((n) => {
        n.delete("period");
        n.delete("hours");
        n.set("from", isoDay(from));
        n.set("to", isoDay(to));
      }),
    setCompare: (on: boolean) => update((n) => (on ? n.delete("compare") : n.set("compare", "off"))),
  };
}

/**
 * When a daily series ends with today, today is not over: its value moves to "partial" (joined to the day before) so
 * a chart draws it apart instead of showing a fall that has not happened.
 */
export function withOngoingLast<T extends Record<string, unknown>>(rows: T[], key: keyof T & string, ongoing: boolean): (T & { partial?: number })[] {
  if (!ongoing || rows.length < 2) return rows;
  const out: (T & { partial?: number })[] = rows.map((r) => ({ ...r }));
  const last = out.length - 1;
  out[last - 1].partial = out[last - 1][key] as number;
  out[last].partial = out[last][key] as number;
  (out[last] as Record<string, unknown>)[key] = undefined;
  return out;
}
