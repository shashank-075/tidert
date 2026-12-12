import { useMemo } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { ArrowLeft } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { TraceWaterfall } from "@/components/traces/TraceWaterfall";
import { tracesDisabled, useTrace } from "@/lib/api/traces";
import { buildTrace } from "@/lib/traces/tree";

/** One trace as a waterfall: the agent, its sub-agents, every tool and model call; a click opens a step's card. */
export default function TraceDetail() {
  const { traceId = "" } = useParams<{ traceId: string }>();
  const nav = useNavigate();
  const q = useTrace(traceId.toLowerCase());
  const trace = useMemo(() => (q.data ? buildTrace(q.data.spans) : null), [q.data]);
  const first = q.data?.spans.find((s) => s.session_id || s.app_id);

  return (
    <PageContainer>
      <div className="mb-4">
        <Button variant="ghost" size="sm" onClick={() => nav(-1)}>
          <ArrowLeft className="mr-1 h-4 w-4" /> back
        </Button>
      </div>
      <SectionHeader
        title={trace?.roots[0] ? `${trace.roots[0].label}${trace.roots[0].detail ? ` · ${trace.roots[0].detail}` : ""}` : traceId}
        description={traceId}
        action={
          first?.session_id ? (
            <Button variant="outline" size="sm" asChild>
              <Link to={`/sessions/${encodeURIComponent(first.session_id)}`}>Open the session</Link>
            </Button>
          ) : undefined
        }
      />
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
          <TraceWaterfall trace={trace} />
          {first?.app_id && (
            <p className="mt-3 text-xs text-muted-foreground">
              App <Link to={`/apps/${encodeURIComponent(first.app_id)}`} className="hover:underline">{first.app_id}</Link>
            </p>
          )}
        </>
      ) : null}
    </PageContainer>
  );
}
