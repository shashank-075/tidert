import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Bot, ChevronDown, GitFork, Pause, Play, RotateCcw, Search, Sparkles, Wrench, X, RefreshCw } from "lucide-react";
import { cn } from "@/lib/utils";
import { reportOf } from "@/lib/traces/failures";
import { defaultOpen, visibleRows, type Step, type Trace } from "@/lib/traces/tree";
import { StepCard } from "./StepCard";
import { ContextLanes } from "./ContextLanes";
import { contextGrowth } from "@/lib/traces/context";
import { agentColor, dur, firstColor, markOf, tok, usd } from "@/lib/traces/format";

const ROW = 34;
const BAD = "hsl(var(--destructive))";

function colorOf(s: Step, steps: Map<string, Step>): string {
  if (s.kind === "agent") return agentColor(s.label);
  let p = s.parentId ? steps.get(s.parentId) : undefined;
  while (p && p.kind !== "agent") p = p.parentId ? steps.get(p.parentId) : undefined;
  if (s.kind === "handoff") {
    const child = s.children.find((c) => c.kind === "agent");
    return child ? agentColor(child.label) : agentColor(p?.label ?? "");
  }
  return agentColor(p?.label ?? s.service);
}

function Icon({ s, className }: { s: Step; className?: string }) {
  const C = s.kind === "agent" ? Bot : s.kind === "model" ? Sparkles : s.kind === "handoff" ? GitFork : Wrench;
  return <C className={className} aria-hidden />;
}

type Props = {
  trace: Trace;
  replay?: boolean;
  focus?: { id: string; n: number };
  errorsSignal?: number;
  onSelect?: (id: string | null) => void;
  bare?: boolean;
  windowOf?: (model: string) => number | undefined;
};

export function TraceWaterfall({ trace, replay = false, focus, errorsSignal = 0, onSelect, bare = false, windowOf }: Props) {
  const growth = useMemo(() => contextGrowth(trace), [trace]);
  const [showContext, setShowContext] = useState(false);
  const [open, setOpen] = useState(() => defaultOpen(trace));
  const [query, setQuery] = useState("");
  const [errorsOnly, setErrorsOnly] = useState(false);
  const [selected, setSelected] = useState<{ id: string; rect: DOMRect } | null>(null);
  const [now, setNow] = useState(replay ? 0 : trace.duration);
  const [playing, setPlaying] = useState(replay);
  const [speed, setSpeed] = useState(2);
  const [scrollTop, setScrollTop] = useState(0);
  const [height, setHeight] = useState(560);
  const body = useRef<HTMLDivElement>(null);
  const selectedRef = useRef<string | null>(null);
  const searchRef = useRef<HTMLInputElement>(null);

  useEffect(() => setOpen(defaultOpen(trace)), [trace]);

  const pending = useRef<string | null>(null);
  const movedAt = useRef(0);
  const openedAt = useRef(0);
  const [tick, setTick] = useState(0);
  const jumpTo = (id: string) => {
    const target = trace.steps.get(id);
    if (!target) return;
    setOpen((o) => {
      const n = new Set(o);
      let p = target.parentId ? trace.steps.get(target.parentId) : undefined;
      while (p) {
        n.add(p.id);
        p = p.parentId ? trace.steps.get(p.parentId) : undefined;
      }
      return n;
    });
    setQuery("");
    setErrorsOnly(false);
    setNow(trace.duration);
    pending.current = id;
    setTick((t) => t + 1);
  };
  const jumpRef = useRef(jumpTo);
  jumpRef.current = jumpTo;
  useEffect(() => {
    if (!focus) return;
    const target = trace.steps.get(focus.id);
    if (!target) return;
    setPlaying(false);
    setNow(trace.duration);
    setQuery("");
    setErrorsOnly(false);
    setOpen((o) => {
      const n = new Set(o);
      let p = target.parentId ? trace.steps.get(target.parentId) : undefined;
      while (p) {
        n.add(p.id);
        p = p.parentId ? trace.steps.get(p.parentId) : undefined;
      }
      return n;
    });
    pending.current = focus.id;
    setTick((t) => t + 1);
  }, [focus, trace]);

  useEffect(() => {
    if (!errorsSignal) return;
    setPlaying(false);
    setNow(trace.duration);
    setErrorsOnly(true);
    body.current?.scrollIntoView({ behavior: "smooth", block: "start" });
  }, [errorsSignal, trace.duration]);

  useEffect(() => {
    onSelect?.(selected?.id ?? null);
  }, [selected?.id, onSelect]);

  useEffect(() => {
    if (!playing) return;
    if (window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      setNow(trace.duration);
      setPlaying(false);
      return;
    }
    let raf = 0;
    let last = performance.now();
    const tick = (t: number) => {
      setNow((n) => {
        const next = Math.min(trace.duration, n + (t - last) * speed);
        if (next >= trace.duration) setPlaying(false);
        return next;
      });
      last = t;
      raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [playing, speed, trace.duration]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setSelected(null);
      if ((e.key === "n" || e.key === "N") && document.activeElement?.tagName !== "INPUT") {
        const failed = [...trace.steps.values()].filter((x) => x.error).sort((a, b) => a.start - b.start);
        if (!failed.length) return;
        const cur = failed.findIndex((x) => x.id === selectedRef.current);
        const next = failed[(cur + (e.key === "N" ? failed.length - 1 : 1)) % failed.length];
        jumpRef.current(next.id);
      }
      if (e.key === "/" && document.activeElement?.tagName !== "INPUT") {
        e.preventDefault();
        searchRef.current?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [trace]);

  useLayoutEffect(() => {
    const el = body.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setHeight(el.clientHeight));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const rows = useMemo(
    () => visibleRows(trace, open, { query, errorsOnly }).filter((r) => r.step.start <= now || !!query || errorsOnly),
    [trace, open, query, errorsOnly, now],
  );
  useLayoutEffect(() => {
    const id = pending.current;
    const el = body.current;
    if (!id || !el) return;
    const i = rows.findIndex((r) => r.step.id === id);
    if (i < 0) return;
    pending.current = null;
    movedAt.current = Date.now();
    el.scrollTop = Math.max(0, i * ROW - el.clientHeight / 3);
    setScrollTop(el.scrollTop);
    el.closest("[data-trace]")?.scrollIntoView({ block: "nearest" });
    requestAnimationFrame(() => {
      const row = el.querySelector(`[data-step="${id}"]`) as HTMLElement | null;
      const bar = (row?.querySelector("[data-bar]") as HTMLElement | null) ?? row;
      if (bar) {
        openedAt.current = el.scrollTop;
        setSelected({ id, rect: bar.getBoundingClientRect() });
      }
      row?.focus({ preventScroll: true });
    });
  }, [rows, tick]);

  const first = Math.max(0, Math.floor(scrollTop / ROW) - 10);
  const last = Math.min(rows.length, Math.ceil((scrollTop + height) / ROW) + 10);
  const D = trace.duration || 1;
  const pct = (v: number) => (v / D) * 100;
  const shown = trace.roots.length ? [...trace.steps.values()].filter((s) => s.start <= now) : [];
  const done = shown.filter((s) => s.end <= now);
  const live = {
    cost: done.filter((s) => s.kind === "model").reduce((a, s) => a + s.cost, 0),
    tokens: done.filter((s) => s.kind === "model").reduce((a, s) => a + s.tokensIn + s.tokensOut, 0),
    models: done.filter((s) => s.kind === "model").length,
    tools: done.filter((s) => s.kind === "tool" || s.kind === "handoff").length,
    errors: done.filter((s) => s.error).length,
    stuck: done.filter((s) => s.kind === "agent" && s.endedOnError).length,
  };

  const toggle = (id: string) =>
    setOpen((o) => {
      const n = new Set(o);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const select = (s: Step, el: HTMLElement) => {
    openedAt.current = body.current?.scrollTop ?? 0;
    setSelected({ id: s.id, rect: el.getBoundingClientRect() });
  };

  const links = rows
    .map((r, i) => ({ r, i }))
    .filter(({ r }) => r.step.kind === "handoff" && r.open && r.step.start <= now)
    .map(({ r, i }) => {
      let lastChild = i;
      for (let j = i + 1; j < rows.length && rows[j].depth > r.depth; j++) if (rows[j].step.parentId === r.step.id) lastChild = j;
      return { step: r.step, from: i, to: lastChild };
    })
    .filter((l) => l.to > l.from);

  const stats: [string, string, boolean?][] = [
    ["Duration", dur(Math.min(now, trace.duration))],
    ["Cost", usd(live.cost)],
    ["Tokens", tok(live.tokens)],
    ["Model calls", String(live.models)],
    ["Tool calls", String(live.tools)],
    ["Errors", live.stuck ? `${live.errors} · ${live.stuck} stopped` : String(live.errors), live.errors > 0],
  ];
  const sel = selected ? trace.steps.get(selected.id) : undefined;
  selectedRef.current = selected?.id ?? null;

  return (
    <div data-trace className={cn("scroll-mt-4 overflow-hidden", !bare && "rounded-xl border border-border bg-card")}>
      <div className="grid grid-cols-3 border-b border-border md:grid-cols-6">
        {stats.map(([k, v, bad]) => (
          <div key={k} className="border-b border-r border-border px-3 py-2.5 last:border-r-0 md:border-b-0">
            <div className="text-xs text-muted-foreground">{k}</div>
            <div className={cn("text-lg font-medium tabular-nums tracking-tight", bad && "text-destructive")}>{v}</div>
          </div>
        ))}
      </div>

      <div className="flex flex-wrap items-center gap-2 border-b border-border px-3 py-2">
        <label className="flex h-9 min-w-[180px] flex-1 items-center gap-2 rounded-md border border-border bg-background/50 px-2.5 focus-within:ring-2 focus-within:ring-ring">
          <Search className="h-3.5 w-3.5 text-muted-foreground" aria-hidden />
          <input
            ref={searchRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search steps, agents, tools, models"
            aria-label="Search the trace"
            className="min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground md:text-sm"
          />
          <kbd className="rounded border border-border px-1.5 font-mono text-[11px] text-muted-foreground">/</kbd>
        </label>
        <button
          type="button"
          aria-pressed={errorsOnly}
          onClick={() => {
            setErrorsOnly((v) => !v);
            setNow(trace.duration);
          }}
          className={cn("h-9 rounded-md border border-border px-3 text-sm", errorsOnly ? "bg-foreground text-background" : "bg-background/50 hover:bg-muted")}
        >
          Errors only
        </button>
        <div className="flex items-center gap-1">
          <button type="button" aria-label={playing ? "Pause" : "Replay"} onClick={() => { if (!playing && now >= trace.duration) setNow(0); if (!playing) setShowContext(true); setPlaying(!playing); }} className="grid h-9 w-9 place-items-center rounded-md border border-border bg-background/50 hover:bg-muted">
            {playing ? <Pause className="h-3.5 w-3.5" /> : <Play className="h-3.5 w-3.5" />}
          </button>
          <button type="button" aria-label="Restart" onClick={() => { setNow(0); setPlaying(true); setShowContext(true); }} className="grid h-9 w-9 place-items-center rounded-md border border-border bg-background/50 hover:bg-muted">
            <RotateCcw className="h-3.5 w-3.5" />
          </button>
          <button type="button" aria-pressed={showContext} onClick={() => setShowContext((v) => !v)} className={cn("h-9 rounded-md border border-border px-3 text-sm", showContext ? "bg-foreground text-background" : "bg-background/50 hover:bg-muted")}>
            Context
          </button>
          <select aria-label="Replay speed" value={speed} onChange={(e) => setSpeed(+e.target.value)} className="h-9 rounded-md border border-border bg-background/50 px-2 text-sm">
            {[0.5, 1, 2, 4, 8].map((v) => <option key={v} value={v}>{v}×</option>)}
          </select>
        </div>
      </div>

      {showContext && <ContextLanes growth={growth} now={now} windowOf={windowOf} />}

      <div className="grid grid-cols-[minmax(150px,38%)_minmax(0,1fr)] border-b border-border text-xs text-muted-foreground" style={{ height: 30 }}>
        <div className="flex items-center border-r border-border pl-3">Steps</div>
        <div className="relative">
          {[0, 1, 2, 3, 4].map((i) => (
            <span key={i} className="absolute top-2 pl-1.5 tabular-nums" style={{ left: `${i * 20}%` }}>{dur((D * i) / 5)}</span>
          ))}
        </div>
      </div>

      <div ref={body} role="tree" aria-label="Trace steps" className="relative max-h-[min(640px,70vh)] overflow-auto overscroll-contain" onScroll={(e) => {
        const top = e.currentTarget.scrollTop;
        setScrollTop(top);
        if (Date.now() - movedAt.current > 600 && Math.abs(top - openedAt.current) > ROW * 2) setSelected(null);
      }}>
        <div style={{ height: rows.length * ROW, position: "relative" }}>
          {rows.slice(first, last).map(({ step: s, depth, open: isOpen, hasChildren }, k) => {
            const i = first + k;
            const c = colorOf(s, trace.steps);
            const bad = s.error || s.endedOnError;
            const running = now < s.end;
            const end = Math.min(s.end, now);
            const w = Math.max(pct(end - s.start), 0.35);
            const right = pct(s.start) + w > 80;
            const point = s.kind === "model" ? growth.byModel.get(s.id) : undefined;
            const toolCtx = s.kind === "tool" || s.kind === "handoff" ? growth.byTool.get(s.id) : undefined;
            const label = running ? "" : s.kind === "model" ? `${dur(s.end - s.start)} · ${usd(s.cost)}` : s.kind === "agent" || s.kind === "handoff" ? `${dur(s.end - s.start)} · ${usd(s.total)}` : dur(s.end - s.start);
            const ctxNote = running ? null : point ? (
              <span className={cn("ml-1.5", point.added < 0 ? "text-amber-400" : "text-sky-400/90")}>
                · ctx {tok(point.tokens)}{point.added !== 0 && ` (${point.added > 0 ? "+" : "−"}${tok(Math.abs(point.added))}${point.added < 0 ? " shrank" : ""})`}
              </span>
            ) : toolCtx && toolCtx.measured && toolCtx.added > 0 ? (
              <span className="ml-1.5 text-sky-400/90" title="How many more input tokens the next model call read, as the provider counted them">· +{tok(toolCtx.added)} ctx</span>
            ) : toolCtx && toolCtx.group > 1 && toolCtx.groupAdded > 0 && toolCtx.lastOfGroup ? (
              <span className="ml-1.5 text-sky-400/80" title="How many more input tokens the next model call read, as the provider counted them, for the tools that ran together">· these {toolCtx.group} tools +{tok(toolCtx.groupAdded)} ctx</span>
            ) : null;
            return (
              <div
                key={s.id}
                data-step={s.id}
                role="treeitem"
                aria-level={depth + 1}
                aria-expanded={hasChildren ? isOpen : undefined}
                aria-selected={selected?.id === s.id}
                tabIndex={0}
                onClick={(e) => {
                  const part = (e.target as HTMLElement).closest("[data-part]") as HTMLElement | null;
                  const child = part ? trace.steps.get(part.dataset.part ?? "") : undefined;
                  if (child) {
                    jumpTo(child.id);
                    return;
                  }
                  select(s, (e.currentTarget.querySelector("[data-bar]") as HTMLElement) ?? e.currentTarget);
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter") select(s, (e.currentTarget.querySelector("[data-bar]") as HTMLElement) ?? e.currentTarget);
                  if (e.key === "ArrowRight" && hasChildren && !isOpen) toggle(s.id);
                  if (e.key === "ArrowLeft" && hasChildren && isOpen) toggle(s.id);
                  if (e.key === "ArrowDown") (e.currentTarget.nextElementSibling as HTMLElement | null)?.focus();
                  if (e.key === "ArrowUp") (e.currentTarget.previousElementSibling as HTMLElement | null)?.focus();
                }}
                className={cn(
                  "absolute inset-x-0 grid cursor-pointer grid-cols-[minmax(150px,38%)_minmax(0,1fr)] items-center hover:bg-muted/50 focus-visible:outline focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
                  selected?.id === s.id && "bg-muted/70",
                  depth === 0 && "bg-card",
                )}
                style={{ top: i * ROW, height: ROW }}
              >
                <div className="flex h-full items-center gap-1.5 overflow-hidden whitespace-nowrap border-r border-border pr-2 text-[13px]" style={{ paddingLeft: 8 + depth * 16 }}>
                  <span
                    className="grid h-4 w-4 flex-none place-items-center rounded text-muted-foreground hover:bg-muted"
                    onClick={(e) => { if (hasChildren) { e.stopPropagation(); toggle(s.id); } }}
                  >
                    {hasChildren && <ChevronDown className={cn("h-3 w-3 transition-transform", !isOpen && "-rotate-90")} />}
                  </span>
                  <span className="grid h-[18px] w-[18px] flex-none place-items-center rounded-[5px]" style={{ background: `color-mix(in srgb, ${bad ? BAD : c} 20%, transparent)`, color: bad ? BAD : c }}>
                    <Icon s={s} className="h-3 w-3" />
                  </span>
                  {running && s.kind !== "agent" && <RefreshCw className="h-3 w-3 flex-none animate-spin text-muted-foreground motion-reduce:animate-none" aria-label="running" />}
                  <span className={cn("truncate", s.kind === "agent" && "font-semibold", s.error && !running && "text-destructive")}>
                    {s.label}
                    {s.detail && s.kind !== "tool" && <span className="ml-1.5 font-normal text-muted-foreground">{s.detail}</span>}
                  </span>
                  {s.endedOnError && !running && <span className="ml-auto flex-none text-xs text-destructive">ended on an error</span>}
                  {reportOf(s) && <span className={cn("flex-none text-xs text-amber-400", !s.endedOnError && "ml-auto")} title={reportOf(s)!.summary}>reported a problem</span>}
                </div>
                <div className="relative h-full" style={{ backgroundImage: "linear-gradient(to right, hsl(var(--border) / .5) 1px, transparent 1px)", backgroundSize: "20% 100%" }}>
                  {s.start <= now && (
                    <>
                      <div data-bar className="absolute top-[9px] flex h-4 items-center justify-center overflow-hidden rounded-[5px] text-white" style={{ left: `${pct(s.start)}%`, width: `${w}%`, background: s.kind === "agent" || s.kind === "handoff" ? "transparent" : s.error ? BAD : c }}>
                        {(s.kind === "agent" || s.kind === "handoff") && <Segments s={s} now={now} steps={trace.steps} hatched={s.kind === "handoff"} />}
                        {s.error && w > 1.2 && <X className="h-2.5 w-2.5" strokeWidth={3} />}
                        {s.retry && w > 1.2 && <RotateCcw className="h-2.5 w-2.5" strokeWidth={3} />}
                      </div>
                      {label && (
                        <span className="pointer-events-none absolute top-2 whitespace-nowrap text-xs tabular-nums text-muted-foreground max-sm:hidden" style={right ? { right: `${100 - pct(s.start) + 0.8}%` } : { left: `calc(${pct(s.start) + w}% + 6px)` }}>
                          {label}
                          {ctxNote}
                          {trace.slowestModel === s.id && <span className="ml-2 rounded-full border border-amber-500/40 bg-amber-500/15 px-2 text-[11px] font-medium text-amber-400">Slowest</span>}
                        </span>
                      )}
                      {s.events.map((ev, n) => {
                        const m = ev.at <= now ? markOf(ev.name, ev.attributes) : null;
                        return m ? (
                          <span
                            key={n}
                            title={`${m.label} · +${dur(ev.at)}`}
                            aria-label={m.label}
                            className="absolute top-[11px] z-[1] h-3 w-3 -translate-x-1/2 rotate-45 rounded-[2px] border-2 border-card shadow"
                            style={{ left: `${Math.min(pct(ev.at), 99.4)}%`, background: m.color }}
                          />
                        ) : null;
                      })}
                    </>
                  )}
                </div>
              </div>
            );
          })}
          {links.map((l) => (
            <div key={l.step.id} aria-hidden className="pointer-events-none absolute w-[1.5px] rounded opacity-60" style={{ background: colorOf(l.step, trace.steps), left: `calc(38% + (100% - 38%) * ${pct(l.step.start) / 100} + 2px)`, top: l.from * ROW + 25, height: (l.to - l.from) * ROW - 8 }} />
          ))}
          {now < trace.duration && (
            <div aria-hidden className="pointer-events-none absolute top-0 z-10 w-px bg-foreground/80" style={{ left: `calc(38% + (100% - 38%) * ${now / D})`, height: Math.max(rows.length * ROW, 40) }} />
          )}
        </div>
        {rows.length === 0 && <div className="p-6 text-center text-sm text-muted-foreground">No step matches.</div>}
      </div>

      <div className="flex flex-wrap gap-3 border-t border-border px-3 py-2 text-xs text-muted-foreground">
        <Legend color={firstColor} label="Agent, its model calls and tools" />
        <Legend hatched label="Waiting" />
        <Legend color={BAD} label="Failed" />
        <span className="inline-flex items-center gap-1"><RotateCcw className="h-3 w-3" /> Succeeded after a failure</span>
        <span className="inline-flex items-center gap-1.5"><i className="inline-block h-2 w-2 rotate-45 rounded-[1px] bg-[#f5a524]" />Compaction</span>
        <span className="inline-flex items-center gap-1.5"><i className="inline-block h-2 w-2 rotate-45 rounded-[1px] bg-[#b07cff]" />Summary</span>
        <span className="ml-auto hidden items-center gap-3 md:inline-flex">
          <span><kbd className="rounded border border-border px-1 font-mono text-[10px]">/</kbd> search</span>
          <span><kbd className="rounded border border-border px-1 font-mono text-[10px]">↑</kbd><kbd className="ml-0.5 rounded border border-border px-1 font-mono text-[10px]">↓</kbd> move</span>
          <span><kbd className="rounded border border-border px-1 font-mono text-[10px]">n</kbd> next error</span>
          <span><kbd className="rounded border border-border px-1 font-mono text-[10px]">esc</kbd> close</span>
        </span>
      </div>

      {sel && selected && <StepCard step={sel} trace={trace} color={colorOf(sel, trace.steps)} anchor={selected.rect} running={now < sel.end} onClose={() => setSelected(null)} onOpen={(id) => jumpTo(id)} toolContext={growth.byTool.get(sel.id)} modelContext={growth.byModel.get(sel.id)} />}
    </div>
  );
}

function Segments({ s, now, steps, hatched }: { s: Step; now: number; steps: Map<string, Step>; hatched: boolean }) {
  const end = Math.min(s.end, now);
  const span = end - s.start || 1;
  const kids = s.children.filter((k) => k.start < now);
  const parts: JSX.Element[] = [];
  let cur = s.start;
  const wait = (from: number, to: number, key: string) =>
    parts.push(<span key={key} className="absolute inset-y-0 rounded" style={{ left: `${((from - s.start) / span) * 100}%`, width: `${((to - from) / span) * 100}%`, background: "repeating-linear-gradient(135deg, transparent 0 4px, hsl(var(--muted-foreground) / .35) 4px 5px)", border: "1px solid hsl(var(--muted-foreground) / .3)" }} />);
  for (const k of kids) {
    if (k.start > cur + 60) wait(cur, k.start, `w${k.id}`);
    const ke = Math.min(k.end, now);
    const c = k.error || k.endedOnError ? BAD : colorOf(k, steps);
    parts.push(<span key={k.id} data-part={k.id} title={`${k.label}${k.error || k.endedOnError ? " · failed" : ""}`} className="absolute inset-y-0 cursor-pointer rounded hover:brightness-125" style={{ left: `${((k.start - s.start) / span) * 100}%`, width: `${Math.max(((ke - k.start) / span) * 100, 0.8)}%`, background: k.kind === "tool" ? `color-mix(in srgb, ${c} 50%, hsl(var(--muted)))` : c, opacity: hatched ? 0.9 : 1 }} />);
    cur = Math.max(cur, ke);
  }
  if (end > cur + 60) wait(cur, end, "tail");
  return <>{parts}</>;
}

function Legend({ color, label, hatched }: { color?: string; label: string; hatched?: boolean }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <i className="inline-block h-2 w-3 rounded-sm" style={hatched ? { background: "repeating-linear-gradient(135deg, transparent 0 3px, hsl(var(--muted-foreground)) 3px 4px)", border: "1px solid hsl(var(--muted-foreground))" } : { background: color }} />
      {label}
    </span>
  );
}
