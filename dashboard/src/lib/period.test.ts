import { describe, expect, it } from "vitest";
import { compare } from "./delta";
import { periodOf, periodParams, spanQuery, withOngoingLast } from "./period";

const now = new Date(2026, 11, 15, 10, 30);

describe("A period", () => {
  it("counts back from now for a preset, with the period of the same length just before", () => {
    const p = periodOf(new URLSearchParams("period=7d"), "30d", now);
    expect(p.id).toBe("7d");
    expect(p.to).toEqual(now);
    expect(p.from).toEqual(new Date(now.getTime() - 7 * 86_400_000));
    expect(p.previous.to).toEqual(p.from);
    expect(p.previous.from).toEqual(new Date(now.getTime() - 14 * 86_400_000));
    expect(spanQuery(p.span)).toBe("hours=168");
    expect(spanQuery(p.previous.span)).toBe(`from=${encodeURIComponent(p.previous.from.toISOString())}&to=${encodeURIComponent(p.from.toISOString())}`);
    expect(p.label).toBe("last 7 days");
    expect(p.previousLabel).toBe("the 7 days before");
  });

  it("covers whole days for an interval, the last day included, compared with as many days before", () => {
    const p = periodOf(new URLSearchParams("from=2026-12-01&to=2026-12-07"), "7d", now);
    expect(p.id).toBe("custom");
    expect(p.from).toEqual(new Date(2026, 11, 1));
    expect(p.to).toEqual(new Date(2026, 11, 8));
    expect(p.days).toBe(7);
    expect(p.previous.from).toEqual(new Date(2026, 10, 24));
    expect(p.previous.to).toEqual(new Date(2026, 11, 1));
  });

  it("falls back on the last preset picked, then on the page's default, and ignores what it cannot read", () => {
    expect(periodOf(new URLSearchParams(""), "7d", now, "90d").id).toBe("90d");
    expect(periodOf(new URLSearchParams(""), "7d", now, null).id).toBe("7d");
    expect(periodOf(new URLSearchParams("period=forever"), "30d", now).id).toBe("30d");
    expect(periodOf(new URLSearchParams("from=2026-12-09&to=2026-12-01"), "30d", now).id).toBe("30d");
  });

  it("reads the hours of older links, and names itself in a link", () => {
    expect(periodOf(new URLSearchParams("hours=168"), "24h", now).id).toBe("7d");
    expect(periodParams(periodOf(new URLSearchParams("period=30d"), "24h", now))).toBe("period=30d");
    expect(periodParams(periodOf(new URLSearchParams("from=2026-12-01&to=2026-12-07"), "24h", now))).toBe("from=2026-12-01&to=2026-12-07");
  });

  it("compares unless turned off, and never all time", () => {
    expect(periodOf(new URLSearchParams("period=7d"), "7d", now).compare).toBe(true);
    expect(periodOf(new URLSearchParams("period=7d&compare=off"), "7d", now).compare).toBe(false);
    expect(periodOf(new URLSearchParams("period=all"), "7d", now).compare).toBe(false);
  });
});

describe("A change since the previous period", () => {
  it("says which way a number moved and whether that is good", () => {
    expect(compare(130, 100, { better: "up" })).toMatchObject({ kind: "change", up: true, text: "+30%", tone: "good" });
    expect(compare(0.13, 0.24, { better: "down", rate: true })).toMatchObject({ kind: "change", up: false, text: "−11 pts", tone: "good" });
    expect(compare(5.2, 4, { better: "down" })).toMatchObject({ kind: "change", text: "+30%", tone: "bad" });
    expect(compare(120, 100, { better: "neutral" })).toMatchObject({ tone: "neutral" });
  });

  it("concludes nothing on too few events, with no previous value, or when nothing moved", () => {
    expect(compare(2, 1, { better: "down", sample: 3 })).toEqual({ kind: "few" });
    expect(compare(10, undefined, { better: "up" })).toEqual({ kind: "unknown", reason: "no-history" });
    expect(compare(undefined, 10, { better: "up" })).toEqual({ kind: "unknown", reason: "loading" });
    expect(compare(100, 100.2, { better: "up" })).toEqual({ kind: "same" });
    expect(compare(0.2, 0.203, { better: "down", rate: true })).toEqual({ kind: "same" });
    expect(compare(4, 0, { better: "down" })).toEqual({ kind: "new", tone: "bad" });
  });
});

describe("A daily series that ends today", () => {
  it("sets today apart, joined to the day before, and leaves a finished period alone", () => {
    const rows = [{ date: "d1", v: 3 }, { date: "d2", v: 5 }, { date: "today", v: 1 }];
    expect(withOngoingLast(rows, "v", true)).toEqual([{ date: "d1", v: 3 }, { date: "d2", v: 5, partial: 5 }, { date: "today", v: undefined, partial: 1 }]);
    expect(withOngoingLast(rows, "v", false)).toBe(rows);
  });
});
