import { Fragment, useState } from "react";
import { Link } from "react-router-dom";
import { ChevronDown, ChevronRight, Filter, X } from "lucide-react";
import { Pager } from "@/components/admin/Pager";
import { AddToDataset } from "@/components/admin/AddToDataset";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { useCallContent, useFailureOccurrences, type FailureCause, type FailureOccurrence } from "@/lib/api/traces";
import { useUserDirectory } from "@/lib/api/auth";
import { argsPreview, readInput, readOutput, toolExchange } from "@/lib/traces/content";

const PAGE = 10;

function when(ns: number): string {
  return new Date(ns / 1e6).toLocaleString(undefined, { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function pretty(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

function stepOf(cause: Pick<FailureCause, "kind" | "step">): string {
  return cause.kind === "tool" ? cause.step : "";
}

/** What the agent sent for this step, read from the model call that asked for it. */
function useSent(o: FailureOccurrence, step: string, kept: boolean, withResult: boolean) {
  const req = useCallContent(o.trace_id, o.request_span_id, kept && !!o.request_span_id && !!step);
  const nxt = useCallContent(o.trace_id, o.next_span_id, kept && withResult && !!o.next_span_id && !!step);
  const ex = req.data ? toolExchange(readOutput(req.data.output), nxt.data ? readInput(nxt.data.input)?.messages ?? null : null, o.call_id, step) : {};
  return { loading: req.isLoading, missing: !!req.error, nextLoading: nxt.isLoading, ...ex };
}

function SentCell({ o, step, kept }: { o: FailureOccurrence; step: string; kept: boolean }) {
  const s = useSent(o, step, kept, false);
  if (!step) return <span className="text-muted-foreground">—</span>;
  if (!kept) return <span className="text-xs italic text-muted-foreground">not kept</span>;
  if (s.loading) return <span className="text-xs text-muted-foreground">…</span>;
  if (!s.args) return <span className="text-xs italic text-muted-foreground">{s.missing ? "not kept for this call" : "not found"}</span>;
  return <span className="block truncate font-mono text-[11.5px]" title={s.args}>{argsPreview(s.args)}</span>;
}

function Details({ o, step, kept, reported }: { o: FailureOccurrence; step: string; kept: boolean; reported: boolean }) {
  const s = useSent(o, step, kept, true);
  const why = !kept
    ? "This gateway does not keep what model calls receive and answer (TIDE_GATEWAY_TRACES_CONTENT)."
    : !o.request_span_id
      ? "No model call of this agent asked for this step in the stored trace."
      : s.missing
        ? "The model call that asked for this step has no stored content: it is older than the content retention, or was made before content was kept."
        : "";
  return (
    <div className="grid gap-4 px-4 py-3 lg:grid-cols-2">
      {step && (
        <div className="min-w-0">
          <div className="mb-1 text-[11.5px] font-medium text-muted-foreground">What the agent sent</div>
          {why ? <p className="text-[12.5px] italic text-muted-foreground">{why}</p>
            : s.loading ? <p className="text-[12.5px] text-muted-foreground">Loading…</p>
            : s.args ? <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/60 p-2 font-mono text-[11.5px]">{pretty(s.args)}</pre>
            : <p className="text-[12.5px] italic text-muted-foreground">The model's answer holds no call to {step}.</p>}
          <div className="mb-1 mt-3 text-[11.5px] font-medium text-muted-foreground">What the model received back</div>
          {why ? null
            : s.nextLoading ? <p className="text-[12.5px] text-muted-foreground">Loading…</p>
            : s.result != null ? <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/60 p-2 font-mono text-[11.5px]">{s.result}</pre>
            : <p className="text-[12.5px] italic text-muted-foreground">{o.next_span_id ? "Not found in the agent's next model call." : "The agent made no model call after this step in this turn."}</p>}
        </div>
      )}
      <div className="min-w-0 space-y-3 text-[12.5px]">
        <div>
          <div className="mb-1 text-[11.5px] font-medium text-muted-foreground">Error as recorded</div>
          <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded border border-destructive/30 bg-destructive/5 p-2 font-mono text-[11.5px] text-destructive">{o.error || "no reason recorded"}</pre>
        </div>
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
          <dt className="text-muted-foreground">Trace</dt><dd className="truncate font-mono text-xs">{o.trace_id}</dd>
          <dt className="text-muted-foreground">Step</dt><dd className="truncate font-mono text-xs">{o.span_id}</dd>
          {o.call_id && <><dt className="text-muted-foreground">Tool call id</dt><dd className="truncate font-mono text-xs">{o.call_id}</dd></>}
          <dt className="text-muted-foreground">Session</dt><dd className="truncate font-mono text-xs">{o.session_id || "—"}</dd>
          <dt className="text-muted-foreground">App</dt><dd className="truncate font-mono text-xs">{o.app_id || "—"}</dd>
        </dl>
        <div className="flex flex-wrap gap-3">
          <Link to={`/traces/${o.trace_id}?step=${o.span_id}`} className="text-primary hover:underline">Open this step in its trace</Link>
          {o.conversation && <Link to={`/sessions/${encodeURIComponent(o.conversation)}`} className="text-primary hover:underline">Open the conversation</Link>}
          <span className="text-primary"><AddToDataset sessionId={o.conversation || undefined} traceId={o.conversation ? undefined : o.trace_id} reason={reported ? "report" : "failure"} label="Add the conversation to a dataset" /></span>
        </div>
      </div>
    </div>
  );
}

/** Every failure of one cause, newest first: who, which conversation, which agent and model, what the agent sent, and a link to the step. */
export function FailureOccurrences({ cause, hours }: { cause: FailureCause; hours: number }) {
  const [cursors, setCursors] = useState<string[]>([]);
  const [user, setUser] = useState("");
  const [session, setSession] = useState("");
  const [open, setOpen] = useState<string | null>(null);
  const q = useFailureOccurrences(cause, hours, { before: cursors.at(-1), user, session, limit: PAGE });
  const users = useUserDirectory();
  const step = stepOf(cause);
  const kept = q.data?.content_kept ?? false;
  const who = (id: string) => users.data?.get(id)?.email || users.data?.get(id)?.display_name || id;
  const filter = (set: (v: string) => void, v: string) => {
    set(v);
    setCursors([]);
    setOpen(null);
  };
  const items = q.data?.items ?? [];
  return (
    <div className="border-t border-border bg-muted/10" aria-label={`Failures of ${cause.step}`}>
      <div className="flex flex-wrap items-center gap-2 px-4 py-2 text-xs text-muted-foreground">
        <span>Each failure, newest first</span>
        {user && <button type="button" onClick={() => filter(setUser, "")} className="inline-flex items-center gap-1 rounded-full border border-border px-2 py-0.5 text-foreground">User {who(user)}<X className="h-3 w-3" aria-label="Clear the user filter" /></button>}
        {session && <button type="button" onClick={() => filter(setSession, "")} className="inline-flex items-center gap-1 rounded-full border border-border px-2 py-0.5 text-foreground">Conversation {session.slice(0, 12)}<X className="h-3 w-3" aria-label="Clear the conversation filter" /></button>}
      </div>
      {q.isLoading ? <TableLoading rows={3} />
        : q.error ? <TableError title="Could not load these failures" description={q.error instanceof Error ? q.error.message : "The gateway did not answer."} onRetry={() => q.refetch()} />
        : !items.length ? <TableEmpty title="No failure of this cause matches" description="Clear the filters, or widen the window." />
        : (
          <table className="w-full table-fixed text-sm">
            <thead className="text-left text-xs text-muted-foreground">
              <tr className="border-b border-border">
                <th className="w-8 px-2 py-2" />
                <th className="w-36 px-2 py-2 font-normal">When</th>
                <th className="w-48 px-2 py-2 font-normal">User</th>
                <th className="w-36 px-2 py-2 font-normal">Conversation</th>
                <th className="w-40 px-2 py-2 font-normal">Agent · model</th>
                {step && <th className="px-2 py-2 font-normal">What the agent sent</th>}
                <th className="w-16 px-2 py-2 text-right font-normal">Took</th>
                <th className="w-20 px-2 py-2" />
              </tr>
            </thead>
            <tbody>
              {items.map((o) => {
                const isOpen = open === o.span_id + o.trace_id;
                return (
                  <Fragment key={o.trace_id + o.span_id}>
                    <tr className="cursor-pointer border-b border-border/50 align-top hover:bg-muted/30" onClick={() => setOpen(isOpen ? null : o.span_id + o.trace_id)}>
                      <td className="px-2 py-2">
                        <button type="button" aria-expanded={isOpen} aria-label={isOpen ? "Hide this failure" : "Show this failure"} className="text-muted-foreground">
                          {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                        </button>
                      </td>
                      <td className="whitespace-nowrap px-2 py-2 text-xs tabular-nums">{when(o.start_ns)}</td>
                      <td className="px-2 py-2 text-xs">
                        {o.user_id ? (
                          <span className="group flex items-center gap-1">
                            <span className="truncate" title={o.user_id}>{who(o.user_id)}</span>
                            {!user && <button type="button" onClick={(e) => { e.stopPropagation(); filter(setUser, o.user_id); }} className="opacity-0 group-hover:opacity-100" aria-label="Only this user"><Filter className="h-3 w-3" /></button>}
                          </span>
                        ) : <span className="text-muted-foreground">unknown</span>}
                      </td>
                      <td className="px-2 py-2 text-xs">
                        {o.conversation ? (
                          <span className="group flex items-center gap-1">
                            <span className="truncate font-mono" title={o.session_id}>{o.conversation}</span>
                            {!session && <button type="button" onClick={(e) => { e.stopPropagation(); filter(setSession, o.conversation); }} className="opacity-0 group-hover:opacity-100" aria-label="Only this conversation"><Filter className="h-3 w-3" /></button>}
                          </span>
                        ) : <span className="text-muted-foreground">—</span>}
                      </td>
                      <td className="px-2 py-2 text-xs">
                        <span className="block truncate">{o.agent || "agent"}{o.sub_agent && <span className="ml-1 rounded bg-muted px-1 text-[10.5px] text-muted-foreground">sub-agent</span>}</span>
                        <span className="block truncate text-muted-foreground">{o.model || "—"}</span>
                      </td>
                      {step && <td className="min-w-0 px-2 py-2"><SentCell o={o} step={step} kept={kept} /></td>}
                      <td className="px-2 py-2 text-right text-xs tabular-nums">{o.duration_ms.toLocaleString()} ms</td>
                      <td className="px-2 py-2 text-right text-xs">
                        <Link to={`/traces/${o.trace_id}?step=${o.span_id}`} onClick={(e) => e.stopPropagation()} className="text-primary hover:underline">Open step</Link>
                      </td>
                    </tr>
                    {isOpen && <tr className="border-b border-border/50"><td colSpan={step ? 8 : 7}><Details o={o} step={step} kept={kept} reported={cause.kind === "reported"} /></td></tr>}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
        )}
      {(cursors.length > 0 || q.data?.next_before) && (
        <Pager
          page={cursors.length + 1}
          hasPrevious={cursors.length > 0}
          hasNext={!!q.data?.next_before}
          loading={q.isFetching}
          onPrevious={() => { setCursors(cursors.slice(0, -1)); setOpen(null); }}
          onNext={() => { if (q.data?.next_before) { setCursors([...cursors, q.data.next_before]); setOpen(null); } }}
        />
      )}
    </div>
  );
}
