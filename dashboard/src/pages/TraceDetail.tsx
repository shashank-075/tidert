import { AddToDataset } from "@/components/admin/AddToDataset";
import { useCallback, useMemo, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { ArrowLeft, Check, ChevronLeft, ChevronRight, Copy, Download } from "lucide-react";
import { PageContainer } from "@/components/admin/Primitives";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { TraceWaterfall } from "@/components/traces/TraceWaterfall";
import { InsightStrip, TraceTabs } from "@/components/traces/TraceAnalysis";
import { tracesDisabled, useTrace, useTraces } from "@/lib/api/traces";
import { useUserDirectory } from "@/lib/api/auth";
import { useModels } from "@/lib/api/config";
import { buildTrace } from "@/lib/traces/tree";
import { insights, type PriceBook, type Windows } from "@/lib/traces/insights";
import { dur, usd } from "@/lib/traces/format";

function useCatalog(): { prices: PriceBook; windows: Windows } {
  const models = useModels();
  return useMemo(() => {
    const rows = models.data?.rows ?? [];
    const find = (m: string) => rows.find((r) => r.alias === m) ?? rows.find((r) => m.endsWith(`/${r.alias}`) || r.alias.endsWith(`/${m}`));
    return {
      prices: (m: string) => {
        const r = find(m);
        return r ? { input: r.cost_per_1k_input_tokens, output: r.cost_per_1k_output_tokens, cacheRead: r.cost_per_1k_cache_read_tokens, cacheWrite: r.cost_per_1k_cache_write_tokens } : undefined;
      },
      windows: (m: string) => find(m)?.max_context_tokens ?? undefined,
    };
  }, [models.data]);
}

/** One trace: what happened in a sentence each, the waterfall of every agent, tool and model call, and where the time and money went. */
export default function TraceDetail() {
  const { traceId = "" } = useParams<{ traceId: string }>();
  const [params, setParams] = useSearchParams();
  const nav = useNavigate();
  const id = traceId.toLowerCase();
  const q = useTrace(id);
  const trace = useMemo(() => (q.data ? buildTrace(q.data.spans) : null), [q.data]);
  const first = q.data?.spans.find((s) => s.session_id || s.app_id || s.user_id);
  const users = useUserDirectory();
  const { prices, windows } = useCatalog();
  const said = useMemo(() => (trace ? insights(trace, prices, windows) : []), [trace, prices, windows]);
  const [focus, setFocus] = useState<{ id: string; n: number } | undefined>(() => {
    const s = params.get("step");
    return s ? { id: s, n: 0 } : undefined;
  });
  const [copied, setCopied] = useState(false);
  const [tab, setTab] = useState("steps");
  const focusOn = useCallback((stepId: string) => {
    setTab("steps");
    setFocus((f) => ({ id: stepId, n: (f?.n ?? 0) + 1 }));
  }, []);
  const [lastStep, setLastStep] = useState<string | null>(() => params.get("step"));
  const onSelect = useCallback(
    (stepId: string | null) => {
      if (stepId) setLastStep(stepId);
      setParams(
        (p) => {
          const n = new URLSearchParams(p);
          if (stepId) n.set("step", stepId);
          else n.delete("step");
          return n;
        },
        { replace: true },
      );
    },
    [setParams],
  );

  const sessionTraces = useTraces({ sessionId: first?.session_id, hours: 24 * 30, limit: 200, enabled: !!first?.session_id });
  const ordered = useMemo(() => [...(sessionTraces.data?.items ?? [])].sort((a, b) => a.start_ns - b.start_ns), [sessionTraces.data]);
  const at = ordered.findIndex((t) => t.trace_id === id);
  const prev = first?.session_id && at > 0 ? ordered[at - 1] : undefined;
  const next = first?.session_id && at >= 0 && at < ordered.length - 1 ? ordered[at + 1] : undefined;

  const root = trace?.roots[0];
  const who = first?.user_id ? users.data?.get(first.user_id)?.email || users.data?.get(first.user_id)?.display_name || first.user_id : "";
  const started = q.data?.spans.length ? new Date(Math.min(...q.data.spans.map((s) => s.start_ns)) / 1e6) : null;

  const exportJson = () => {
    const blob = new Blob([JSON.stringify(q.data, null, 2)], { type: "application/json" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = `trace-${id}.json`;
    a.click();
    URL.revokeObjectURL(a.href);
  };

  return (
    <PageContainer>
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <Button variant="ghost" size="sm" onClick={() => nav(-1)}>
          <ArrowLeft className="mr-1 h-4 w-4" /> Back
        </Button>
        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          {first?.session_id && (
            <>
              {prev ? (
                <Button variant="outline" size="sm" asChild>
                  <Link to={`/traces/${prev.trace_id}`}><ChevronLeft className="mr-1 h-4 w-4" />Previous message</Link>
                </Button>
              ) : (
                <Button variant="outline" size="sm" disabled><ChevronLeft className="mr-1 h-4 w-4" />Previous message</Button>
              )}
              {next ? (
                <Button variant="outline" size="sm" asChild>
                  <Link to={`/traces/${next.trace_id}`}>Next message<ChevronRight className="ml-1 h-4 w-4" /></Link>
                </Button>
              ) : (
                <Button variant="outline" size="sm" disabled>Next message<ChevronRight className="ml-1 h-4 w-4" /></Button>
              )}
              <Button variant="outline" size="sm" asChild>
                <Link to={`/sessions/${encodeURIComponent(first.session_id)}`}>Open the session</Link>
              </Button>
            </>
          )}
          {q.data && (
            <Button variant="outline" size="sm" onClick={exportJson}>
              <Download className="mr-1 h-4 w-4" /> Export JSON
            </Button>
          )}
        </div>
      </div>

      <header className="mb-4">
        <h2 className="text-xl font-semibold tracking-tight">
          {root ? <>{root.label}{root.detail && <span className="font-normal text-muted-foreground"> · {root.detail}</span>}</> : "Trace"}
        </h2>
        <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
          {who && <Link to={`/users/${encodeURIComponent(first!.user_id!)}`} className="hover:text-foreground">{who}</Link>}
          {first?.app_id && <Link to={`/apps/${encodeURIComponent(first.app_id)}`} className="hover:text-foreground">{first.app_id}</Link>}
          {started && <span>{started.toLocaleString()}</span>}
          {trace && <span>{dur(trace.duration)} · {usd(trace.cost)}</span>}
          <button
            type="button"
            onClick={() => void navigator.clipboard?.writeText(id).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1400); })}
            className="inline-flex items-center gap-1 font-mono text-xs hover:text-foreground"
            title="Copy the trace id"
          >
            {id.slice(0, 16)}… {copied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
          </button>
          {trace && <AddToDataset traceId={id} sessionId={first?.session_id} label={first?.session_id ? "Add this turn to a dataset" : "Add to a dataset"} />}
        </div>
      </header>

      {!/^[0-9a-f]{32}$/i.test(traceId) ? (
        <TableEmpty title="Not a trace id" description="A trace id is 32 hexadecimal characters." />
      ) : q.isLoading ? (
        <TableLoading rows={10} />
      ) : tracesDisabled(q.error) ? (
        <TableEmpty title="No trace with this id" description="It may be past the retention, or traces are not stored on this gateway (TIDE_GATEWAY_TRACES)." />
      ) : q.error ? (
        <TableError title="Could not load the trace" onRetry={() => q.refetch()} />
      ) : trace ? (
        <>
          {q.data?.truncated && <p className="mb-3 text-sm text-amber-400">This trace has more steps than the gateway returns at once; the latest ones are not shown.</p>}
          <InsightStrip items={said} onFocus={focusOn} onErrors={() => setTab("errors")} />
          <TraceTabs
            trace={trace}
            prices={prices}
            windows={windows}
            onFocus={focusOn}
            tab={tab}
            onTab={setTab}
            selected={lastStep}
            steps={<TraceWaterfall trace={trace} focus={focus} onSelect={onSelect} bare windowOf={windows} />}
          />
        </>
      ) : null}
    </PageContainer>
  );
}
