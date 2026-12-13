import { Fragment, useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { AlertTriangle, ArrowLeft, ChevronRight, CircleStop, Play } from "lucide-react";
import { Bar, BarChart, CartesianGrid, Legend, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { PageContainer, SectionHeader, StatCard } from "@/components/admin/Primitives";
import { Pager } from "@/components/admin/Pager";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { useModels } from "@/lib/api/config";
import {
  isActive,
  useComparison,
  useEstimate,
  useRun,
  useRuns,
  useStartRun,
  useStopRun,
  type EvalResult,
  type EvalRun,
  type ReplayMode,
  type RunStatus,
  type ToolUse,
} from "@/lib/api/evals";
import { dur, tok, usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";

const field = "h-9 w-full rounded-md border border-input bg-background px-2.5 text-sm";

const STATUS: Record<RunStatus, { label: string; className: string }> = {
  queued: { label: "Waiting for a runner", className: "bg-muted text-muted-foreground" },
  running: { label: "Running", className: "bg-primary/15 text-primary" },
  done: { label: "Done", className: "bg-emerald-500/15 text-emerald-400" },
  stopped: { label: "Stopped", className: "bg-amber-500/15 text-amber-400" },
  failed: { label: "Failed", className: "bg-destructive/15 text-destructive" },
};

function StatusBadge({ s }: { s: RunStatus }) {
  return <span className={cn("inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium", STATUS[s].className)}>{STATUS[s].label}</span>;
}

function SpendBar({ spent, budget }: { spent: number; budget: number }) {
  const pct = budget > 0 ? Math.min(100, (spent / budget) * 100) : 0;
  return (
    <div className="min-w-32">
      <div className="flex justify-between text-xs tabular-nums"><span>{usd(spent)}</span><span className="text-muted-foreground">of {usd(budget)}</span></div>
      <div className="mt-1 h-1.5 overflow-hidden rounded-full bg-muted" role="progressbar" aria-valuenow={Math.round(pct)} aria-label="Budget spent">
        <div className={cn("h-full rounded-full", pct >= 90 ? "bg-amber-400" : "bg-primary")} style={{ width: `${pct}%` }} />
      </div>
    </div>
  );
}

const METHOD: Record<string, string> = {
  model_prices: "at the model's prices",
  original_rate: "at the original's measured cost per token",
  original_cost: "what the original cost",
  unpriced: "no price known",
};

/** Starts a replay of a dataset's cases; the estimate is shown before anything is sent. */
export function StartReplayDialog({ dataset, name, open, onClose }: { dataset: number; name: string; open: boolean; onClose: () => void }) {
  const models = useModels();
  const [title, setTitle] = useState("");
  const [model, setModel] = useState("");
  const [mode, setMode] = useState<ReplayMode>("recorded");
  const [from, setFrom] = useState(1);
  const [limited, setLimited] = useState(false);
  const [messages, setMessages] = useState(10);
  const [budget, setBudget] = useState("");
  const n = limited ? Math.max(1, messages) : 0;
  const fromMessage = Math.max(1, from);
  const est = useEstimate(open ? dataset : 0, model, fromMessage, n);
  const start = useStartRun();
  const nav = useNavigate();
  const total = est.data?.total_usd ?? 0;
  useEffect(() => {
    if (est.data && budget === "") setBudget(String(Math.max(1, Math.ceil(est.data.total_usd * 1.2))));
  }, [est.data, budget]);
  const budgetUSD = Number(budget);
  const chat = (models.data?.rows ?? []).filter((m) => m.kind === "chat" && !m.archived_at);
  return (
    <Dialog open={open} onOpenChange={(o) => { if (!o) { onClose(); start.reset(); } }}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Replay {name}</DialogTitle>
          <DialogDescription>Each conversation is played again on the runtime that takes the run, message by message, and compared with what it cost then.</DialogDescription>
        </DialogHeader>
        <form
          id="start-replay"
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (!(budgetUSD > 0)) return;
            start.mutate(
              { dataset_id: dataset, name: title.trim(), mode, model, from_message: fromMessage, messages: n, budget_usd: budgetUSD },
              { onSuccess: (r) => { onClose(); nav(`/replays/${r.id}`); } },
            );
          }}
        >
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="block text-sm">
              Name
              <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="New compaction, Sonnet" className={field} />
            </label>
            <label className="block text-sm">
              Model
              <select value={model} onChange={(e) => setModel(e.target.value)} className={field} aria-label="Model">
                <option value="">The agent's own</option>
                {chat.map((m) => <option key={m.alias} value={m.alias}>{m.alias}</option>)}
              </select>
            </label>
          </div>
          <fieldset className="space-y-2 text-sm">
            <legend className="mb-1">Tools</legend>
            <label className="flex items-start gap-2">
              <input type="radio" name="mode" checked={mode === "recorded"} onChange={() => setMode("recorded")} className="mt-1" />
              <span><span className="font-medium">Answer from the recording</span><span className="block text-xs text-muted-foreground">Each tool returns what it returned then. Nothing real is read or written: only the runtime and the model change.</span></span>
            </label>
            <label className="flex items-start gap-2">
              <input type="radio" name="mode" checked={mode === "live"} onChange={() => setMode("live")} className="mt-1" />
              <span><span className="font-medium">Run for real</span><span className="block text-xs text-muted-foreground">Tools run against the runner's environment, to see whether a failing tool is fixed. Only a runtime that allows live replays (staging) takes it.</span></span>
            </label>
          </fieldset>
          <div className="grid gap-3 sm:grid-cols-2">
            <fieldset className="text-sm">
              <legend className="mb-1">Messages</legend>
              <label className="flex items-center gap-2">
                From message
                <input type="number" min={1} value={from} onChange={(e) => setFrom(Number(e.target.value))} className="h-8 w-20 rounded-md border border-input bg-background px-2 text-sm" aria-label="From message" />
              </label>
              {fromMessage > 1 && <span className="mt-1 block text-xs text-muted-foreground">The conversation starts with the original's history before it, as it stood then.</span>}
              <label className="mt-2 flex items-center gap-2"><input type="radio" checked={!limited} onChange={() => setLimited(false)} /> Every message that follows</label>
              <label className="mt-1 flex items-center gap-2">
                <input type="radio" checked={limited} onChange={() => setLimited(true)} /> Only
                <input type="number" min={1} value={messages} onChange={(e) => { setMessages(Number(e.target.value)); setLimited(true); }} className="h-8 w-20 rounded-md border border-input bg-background px-2 text-sm" aria-label="Number of messages" />
                messages
              </label>
            </fieldset>
            <label className="block text-sm">
              Budget (USD)
              <input type="number" min={0.01} step="0.01" value={budget} onChange={(e) => setBudget(e.target.value)} className={field} aria-label="Budget in USD" />
              <span className="mt-1 block text-xs text-muted-foreground">The run stops before a message once the gateway has measured this much.</span>
            </label>
          </div>
          <div className="rounded-lg border border-border">
            <div className="flex items-baseline justify-between border-b border-border px-3 py-2 text-sm">
              <span className="font-medium">Estimate</span>
              <span className="font-mono text-lg tabular-nums">{est.isLoading ? "…" : `~${usd(total)}`}</span>
            </div>
            {est.error ? <p className="px-3 py-2 text-sm text-destructive">{(est.error as Error).message}</p> : (
              <ul className="max-h-40 divide-y divide-border/60 overflow-y-auto text-xs">
                {(est.data?.cases ?? []).map((c) => (
                  <li key={c.case_id} className="flex items-center justify-between gap-3 px-3 py-1.5">
                    <span className="truncate">{c.title || c.session_id}</span>
                    <span className="shrink-0 tabular-nums text-muted-foreground">
                      {c.messages ? `messages ${c.from_message} to ${c.from_message + c.messages - 1} of ${c.of_messages}` : `none: it has ${c.of_messages} messages`} · {tok(c.tokens_in)} in · <span className="text-foreground">{usd(c.usd)}</span> {METHOD[c.method]}
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </div>
          {budgetUSD > 0 && total > budgetUSD && (
            <p className="flex items-center gap-1.5 text-sm text-amber-400"><AlertTriangle className="h-4 w-4" /> The estimate is over the budget: the run will stop when it reaches it.</p>
          )}
          {start.isError && <p className="text-sm text-destructive">{(start.error as Error).message}</p>}
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button type="submit" form="start-replay" disabled={!(budgetUSD > 0) || start.isPending || !est.data?.cases.length}>
            <Play className="mr-1 h-4 w-4" /> {start.isPending ? "Starting…" : `Start · up to ${budgetUSD > 0 ? usd(budgetUSD) : "…"}`}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function messageRange(r: EvalRun) {
  const from = Math.max(1, r.from_message ?? 1);
  if (r.messages) return from > 1 ? `messages ${from} to ${from + r.messages - 1}` : `first ${r.messages} messages`;
  return from > 1 ? `from message ${from}` : "every message";
}

function progress(r: EvalRun) {
  return `${r.done + r.failed} of ${r.cases}`;
}

/** Replays of datasets on new versions of the agent, newest first. */
export default function Replays() {
  const [cursors, setCursors] = useState<number[]>([]);
  const q = useRuns(cursors.at(-1));
  const items = q.data?.items ?? [];
  return (
    <PageContainer>
      <SectionHeader
        title="Replays"
        description="Past conversations played again on a new version of your agent, each message beside what it cost and did then. Start one from a dataset."
      />
      {q.isLoading ? <TableLoading rows={4} /> : q.error ? <TableError title="Could not load the replays" onRetry={() => q.refetch()} /> : !items.length ? (
        <TableEmpty title="No replay yet" description="Open a dataset and press Replay." />
      ) : (
        <div className="rounded-xl border border-border bg-card">
          <table className="w-full text-sm">
            <thead className="text-left text-xs text-muted-foreground">
              <tr className="border-b border-border">
                <th className="px-3 py-2 font-normal">Replay</th>
                <th className="px-3 py-2 font-normal">Status</th>
                <th className="px-3 py-2 text-right font-normal">Cases</th>
                <th className="px-3 py-2 font-normal">Spent</th>
                <th className="px-3 py-2 text-right font-normal">Started</th>
              </tr>
            </thead>
            <tbody>
              {items.map((r) => (
                <tr key={r.id} className="border-b border-border/60 hover:bg-muted/30">
                  <td className="px-3 py-2">
                    <Link to={`/replays/${r.id}`} className="font-medium hover:underline">{r.name || `Replay #${r.id}`}</Link>
                    <span className="block truncate text-xs text-muted-foreground">{r.dataset_name} · {r.model || "agent's model"} · {r.mode === "live" ? "tools for real" : "tools from the recording"}</span>
                  </td>
                  <td className="px-3 py-2"><StatusBadge s={r.status} /></td>
                  <td className="px-3 py-2 text-right tabular-nums">{progress(r)}</td>
                  <td className="px-3 py-2"><SpendBar spent={r.spent_usd} budget={r.budget_usd} /></td>
                  <td className="whitespace-nowrap px-3 py-2 text-right text-xs tabular-nums text-muted-foreground">{new Date(r.created_at).toLocaleString()}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {(cursors.length > 0 || q.data?.next_before) && (
            <div className="px-3 pb-3">
              <Pager
                page={cursors.length + 1}
                hasPrevious={cursors.length > 0}
                hasNext={!!q.data?.next_before}
                loading={q.isFetching}
                onPrevious={() => setCursors(cursors.slice(0, -1))}
                onNext={() => q.data?.next_before && setCursors([...cursors, q.data.next_before])}
              />
            </div>
          )}
        </div>
      )}
    </PageContainer>
  );
}

function change(before: number, after: number): { text: string; accent?: "primary" | "destructive" } {
  if (before <= 0) return { text: "—" };
  const pct = ((after - before) / before) * 100;
  return { text: `${pct > 0 ? "+" : ""}${pct.toFixed(0)}%`, accent: pct <= 0 ? "primary" : "destructive" };
}

function Verdicts({ r }: { r: EvalResult }) {
  const entries = Object.entries(r.verdicts).filter(([, v]) => v > 0);
  if (!entries.length) return null;
  return <span className="text-xs text-muted-foreground">{entries.map(([k, v]) => `${v} ${k.replace(/_/g, " ")}`).join(" · ")}</span>;
}

const PAGE = 25;

function CaseComparison({ run, r, live }: { run: number; r: EvalResult; live: boolean }) {
  const q = useComparison(run, r.case_id, live);
  const [page, setPage] = useState(0);
  const [open, setOpen] = useState<number | null>(null);
  const c = q.data;
  const chart = useMemo(() => (c?.messages ?? []).filter((m) => m.replay).map((m) => ({ n: m.n, then: m.original.cost_usd, now: m.replay?.cost_usd ?? 0 })), [c]);
  if (q.isLoading) return <TableLoading rows={4} />;
  if (q.error || !c) return <TableError title="Could not compare this case" onRetry={() => q.refetch()} />;
  if (!c.compared_messages) {
    return <TableEmpty title={r.status === "pending" ? "Not started yet" : "No message replayed yet"} description={r.error || "Each message appears here beside its original as soon as it is replayed."} />;
  }
  const cost = change(c.original.cost_usd, c.replay.cost_usd);
  const tokens = change(c.original.tokens_in, c.replay.tokens_in);
  const time = change(c.original.duration_ms, c.replay.duration_ms);
  const peak = change(c.original.peak_context_tokens, c.replay.peak_context_tokens);
  const estimated = c.messages.some((m) => m.replay && m.original.estimated);
  const rows = c.messages.slice(page * PAGE, (page + 1) * PAGE);
  return (
    <div className="space-y-4">
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <StatCard label={`Cost, ${c.compared_messages} messages`} value={usd(c.replay.cost_usd)} hint={`then ${usd(c.original.cost_usd)}${estimated ? " (partly estimated)" : ""}`} />
        <StatCard label="Cost change" value={cost.text} accent={cost.accent} hint={c.original.cost_usd > 0 ? `${usd(c.original.cost_usd - c.replay.cost_usd)} saved` : undefined} />
        <StatCard label="Input tokens" value={tok(c.replay.tokens_in)} hint={`then ${tok(c.original.tokens_in)} · ${tokens.text}`} accent={tokens.accent} />
        <StatCard label="Largest context" value={tok(c.replay.peak_context_tokens)} hint={`then ${tok(c.original.peak_context_tokens)} · ${peak.text}`} accent={peak.accent} />
        <StatCard label="Time" value={dur(c.replay.duration_ms)} hint={`then ${c.original.duration_ms ? dur(c.original.duration_ms) : "not recorded"} · ${time.text}`} accent={time.accent} />
        <StatCard label="Compaction" value={usd(c.replay.compaction_usd)} hint={`then ${usd(c.original.compaction_usd)}`} />
        <StatCard label="Cache reads" value={tok(c.replay.cache_read_tokens)} hint={`then ${tok(c.original.cache_read_tokens)}`} />
        <StatCard label="Model calls" value={c.replay.calls} hint={`then ${c.original.measured ? c.original.calls : "not measured"}`} />
      </div>
      <div className="h-64 rounded-xl border border-border bg-card p-3" aria-label="Cost per message, then and now">
        <ResponsiveContainer width="100%" height="100%">
          <BarChart data={chart}>
            <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" vertical={false} />
            <XAxis dataKey="n" tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} />
            <YAxis tickFormatter={(v: number) => usd(v)} width={64} tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} />
            <Tooltip
              contentStyle={{ background: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 12 }}
              labelFormatter={(n) => `Message ${n}`}
              formatter={(v: number, name: string) => [usd(v), name === "then" ? "Original" : "Replay"]}
            />
            <Legend wrapperStyle={{ fontSize: 12 }} formatter={(v) => (v === "then" ? "Original" : "Replay")} />
            <Bar dataKey="then" fill="hsl(var(--muted-foreground))" radius={[2, 2, 0, 0]} />
            <Bar dataKey="now" fill="hsl(var(--primary))" radius={[2, 2, 0, 0]} />
          </BarChart>
        </ResponsiveContainer>
      </div>
      <div className="rounded-xl border border-border bg-card">
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-muted-foreground">
            <tr className="border-b border-border">
              <th className="px-3 py-2 font-normal">Message</th>
              <th className="px-3 py-2 text-right font-normal">Cost then / now</th>
              <th className="px-3 py-2 text-right font-normal">Input then / now</th>
              <th className="px-3 py-2 text-right font-normal">Largest context then / now</th>
              <th className="px-3 py-2 text-right font-normal">Time then / now</th>
              <th className="px-3 py-2 text-right font-normal">Calls then / now</th>
              <th className="px-3 py-2 text-right font-normal">Compaction then / now</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((m) => (
              <Fragment key={m.n}>
                <tr
                  className="cursor-pointer border-b border-border/60 hover:bg-muted/30"
                  aria-expanded={open === m.n}
                  onClick={() => setOpen(open === m.n ? null : m.n)}
                >
                  <td className="px-3 py-1.5 tabular-nums">
                    <ChevronRight className={cn("mr-1 inline h-3.5 w-3.5 text-muted-foreground transition-transform", open === m.n && "rotate-90")} />
                    {m.n} <span className="text-xs text-muted-foreground">{new Date(m.at).toLocaleString()}</span>
                  </td>
                  <td className="px-3 py-1.5 text-right tabular-nums">
                    {usd(m.original.cost_usd)}{m.original.estimated && <span title="Not measured by the gateway: estimated from the tokens" className="text-muted-foreground">*</span>}
                    {" / "}{m.replay ? <Delta before={m.original.cost_usd} after={m.replay.cost_usd} /> : <span className="text-muted-foreground">—</span>}
                  </td>
                  <td className="px-3 py-1.5 text-right tabular-nums">{tok(m.original.tokens_in)} / {m.replay ? tok(m.replay.tokens_in) : "—"}</td>
                  <td className="px-3 py-1.5 text-right tabular-nums">{m.original.measured ? tok(m.original.peak_context_tokens) : "—"} / {m.replay ? tok(m.replay.peak_context_tokens) : "—"}</td>
                  <td className="px-3 py-1.5 text-right tabular-nums">{m.original.duration_ms ? dur(m.original.duration_ms) : "—"} / {m.replay ? dur(m.replay.duration_ms) : "—"}</td>
                  <td className="px-3 py-1.5 text-right tabular-nums">{m.original.measured ? m.original.calls : "—"} / {m.replay ? m.replay.calls : "—"}</td>
                  <td className="px-3 py-1.5 text-right tabular-nums">{usd(m.original.compaction_usd)} / {m.replay ? usd(m.replay.compaction_usd) : "—"}</td>
                </tr>
                {open === m.n && (
                  <tr className="border-b border-border/60 bg-muted/20">
                    <td colSpan={7} className="px-3 py-3">
                      <div className="grid gap-4 sm:grid-cols-2">
                        <ToolList title="Tools then" tools={m.original.tools} />
                        <ToolList title="Tools now" tools={m.replay?.tools} />
                      </div>
                    </td>
                  </tr>
                )}
              </Fragment>
            ))}
          </tbody>
        </table>
        {c.messages.length > PAGE && (
          <div className="px-3 pb-3">
            <Pager
              page={page + 1}
              hasPrevious={page > 0}
              hasNext={(page + 1) * PAGE < c.messages.length}
              onPrevious={() => setPage(page - 1)}
              onNext={() => setPage(page + 1)}
            />
          </div>
        )}
      </div>
      {estimated && <p className="text-xs text-muted-foreground">* The gateway did not measure these messages of the original: their cost is its tokens at the cost per token it measured for the rest of the conversation.</p>}
    </div>
  );
}

/** What each tool added to a message's context: its calls and the tokens of their results. */
function ToolList({ title, tools }: { title: string; tools?: ToolUse[] }) {
  const most = Math.max(1, ...(tools ?? []).map((t) => t.tokens));
  return (
    <div aria-label={title}>
      <p className="mb-1.5 text-xs font-medium text-muted-foreground">{title}</p>
      {!tools?.length ? <p className="text-xs text-muted-foreground">No tool call traced.</p> : (
        <ul className="space-y-1 text-xs">
          {tools.map((t) => (
            <li key={t.name} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3">
              <span className="truncate font-mono">{t.name} <span className="text-muted-foreground">×{t.calls}</span></span>
              <span className="tabular-nums">{tok(t.tokens)}</span>
              <span className="col-span-2 h-1 overflow-hidden rounded-full bg-muted"><span className="block h-full rounded-full bg-primary/70" style={{ width: `${(t.tokens / most) * 100}%` }} /></span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function Delta({ before, after }: { before: number; after: number }) {
  const better = after <= before;
  return <span className={cn(better ? "text-emerald-400" : "text-destructive")}>{usd(after)}</span>;
}

/** One replay: its progress, spend, and each case's messages beside their originals. */
export function ReplayDetail() {
  const { id: raw = "" } = useParams<{ id: string }>();
  const id = Number(raw) || 0;
  const q = useRun(id);
  const stop = useStopRun();
  const [picked, setPicked] = useState<number | undefined>();
  const run = q.data?.run;
  const results = q.data?.results ?? [];
  const current = results.find((r) => r.case_id === picked) ?? results.find((r) => r.status === "running") ?? results[0];
  return (
    <PageContainer>
      <div className="mb-3">
        <Button variant="ghost" size="sm" asChild><Link to="/replays"><ArrowLeft className="mr-1 h-4 w-4" /> Replays</Link></Button>
      </div>
      {q.isLoading ? <TableLoading rows={6} /> : q.error || !run ? <TableEmpty title="No such replay" description="It may have been deleted with its dataset." /> : (
        <>
          <SectionHeader
            title={run.name || `Replay #${run.id}`}
            description={`${run.dataset_name} · ${run.model || "the agent's model"} · ${run.mode === "live" ? "tools run for real" : "tools answer from the recording"} · ${messageRange(run)}${run.created_by ? ` · started by ${run.created_by}` : ""}`}
            action={isActive(run.status) && (
              <Button variant="outline" size="sm" disabled={run.stop_requested || stop.isPending} onClick={() => stop.mutate(run.id)}>
                <CircleStop className="mr-1 h-4 w-4" /> {run.stop_requested ? "Stopping…" : "Stop"}
              </Button>
            )}
          />
          <div className="mb-4 flex flex-wrap items-center gap-4 rounded-xl border border-border bg-card px-4 py-3 text-sm">
            <StatusBadge s={run.status} />
            <span className="tabular-nums">{progress(run)} cases</span>
            <SpendBar spent={run.spent_usd} budget={run.budget_usd} />
            <span className="text-xs text-muted-foreground">estimated {usd(run.estimate_usd)}</span>
            {run.runner && <span className="text-xs text-muted-foreground">runner {run.runner}</span>}
            <Link to={`/experiments/${encodeURIComponent(run.experiment)}`} className="ml-auto text-xs text-primary hover:underline">Open as an experiment</Link>
            {run.error && <span className={cn("w-full text-xs", run.status === "failed" ? "text-destructive" : "text-amber-400")}>{run.error}</span>}
            {run.status === "queued" && <span className="w-full text-xs text-muted-foreground">Waiting for a runner next to the runtime under test to take it.</span>}
          </div>
          {results.length > 1 && (
            <div className="mb-4 flex flex-wrap gap-2" role="tablist" aria-label="Cases">
              {results.map((r) => (
                <button
                  key={r.case_id}
                  type="button"
                  role="tab"
                  aria-selected={current?.case_id === r.case_id}
                  onClick={() => setPicked(r.case_id)}
                  className={cn("rounded-md border px-2.5 py-1 text-xs", current?.case_id === r.case_id ? "border-primary bg-primary/10" : "border-border hover:bg-muted/40")}
                >
                  {r.title || r.source_session_id} · {r.status}
                </button>
              ))}
            </div>
          )}
          {current && (
            <section aria-label="Case comparison" className="space-y-2">
              <div className="flex flex-wrap items-baseline gap-x-3 text-sm">
                <span className="font-medium">{current.title || current.source_session_id}</span>
                <Link to={`/sessions/${encodeURIComponent(current.source_session_id)}`} className="text-xs text-primary hover:underline">original</Link>
                {current.replay_session_id && <Link to={`/sessions/${encodeURIComponent(current.replay_session_id)}`} className="text-xs text-primary hover:underline">replay</Link>}
                <Verdicts r={current} />
                {current.error && <span className="text-xs text-amber-400">{current.error}</span>}
              </div>
              <CaseComparison run={run.id} r={current} live={isActive(run.status)} />
            </section>
          )}
        </>
      )}
    </PageContainer>
  );
}
