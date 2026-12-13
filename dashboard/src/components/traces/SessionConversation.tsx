import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Pager } from "@/components/admin/Pager";
import { GatewayApiError } from "@/lib/api/client";
import { useCallContent, useTrace } from "@/lib/api/traces";
import { readInput, readOutput } from "@/lib/traces/content";
import { buildTrace } from "@/lib/traces/tree";

const PER_PAGE = 10;

function Turn({ traceId, index }: { traceId: string; index: number }) {
  const q = useTrace(traceId);
  const trace = useMemo(() => (q.data ? buildTrace(q.data.spans) : null), [q.data]);
  const root = trace?.roots.find((r) => r.kind === "agent");
  const models = (root?.children ?? []).filter((c) => c.kind === "model").sort((a, b) => a.start - b.start);
  const first = models[0];
  const last = models[models.length - 1];
  const asked = useCallContent(traceId, first?.id ?? "", !!first);
  const answered = useCallContent(traceId, last?.id ?? "", !!last);
  const question = [...(readInput(asked.data?.input ?? "")?.messages ?? [])].reverse().find((m) => m.role === "user")?.text;
  const answer = readOutput(answered.data?.output ?? "").map((m) => m.text).filter(Boolean).join("\n");
  const off = asked.error instanceof GatewayApiError && asked.error.status === 404;
  return (
    <li className="border-b border-border px-4 py-3 last:border-b-0">
      <div className="mb-1.5 flex items-baseline justify-between text-xs text-muted-foreground">
        <span className="font-medium text-foreground">Message {index + 1}</span>
        <Link to={`/traces/${traceId}`} className="hover:text-foreground hover:underline">Open its trace</Link>
      </div>
      {q.isLoading || asked.isLoading ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : off ? (
        <p className="text-sm italic text-muted-foreground">Not kept: this gateway does not store what model calls receive and answer.</p>
      ) : (
        <div className="space-y-2">
          {question && <p className="ml-auto max-w-[85%] whitespace-pre-wrap rounded-lg rounded-tr-sm bg-primary/10 px-3 py-2 text-sm">{question}</p>}
          {answer ? <p className="max-w-[85%] whitespace-pre-wrap rounded-lg rounded-tl-sm bg-muted/60 px-3 py-2 text-sm">{answer.length > 1200 ? `${answer.slice(0, 1200)}…` : answer}</p> : <p className="text-sm text-muted-foreground">No text answer: the turn ended on tool calls.</p>}
        </div>
      )}
    </li>
  );
}

/** The conversation itself, in order: what the user wrote and what the agent answered, each message linked to its trace. */
export function SessionConversation({ traceIds }: { traceIds: string[] }) {
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState(0);
  const pages = Math.max(1, Math.ceil(traceIds.length / PER_PAGE));
  if (!traceIds.length) return null;
  return (
    <section className="mt-4 overflow-hidden rounded-xl border border-border bg-card">
      <header className="flex flex-wrap items-center gap-x-3 border-b border-border px-4 py-3">
        <h3 className="text-sm font-semibold">Conversation</h3>
        <p className="text-xs text-muted-foreground">What the user wrote and what the agent answered, message by message</p>
        {!open && <button type="button" onClick={() => setOpen(true)} className="ml-auto text-xs text-primary hover:underline">Show the conversation</button>}
      </header>
      {open && (
        <>
          <ol>{traceIds.slice(page * PER_PAGE, (page + 1) * PER_PAGE).map((id, i) => <Turn key={id} traceId={id} index={page * PER_PAGE + i} />)}</ol>
          {pages > 1 && (
            <div className="px-4 pb-3">
              <Pager page={page + 1} label={`${traceIds.length} messages`} hasPrevious={page > 0} hasNext={page < pages - 1} onPrevious={() => setPage((p) => p - 1)} onNext={() => setPage((p) => p + 1)} />
            </div>
          )}
        </>
      )}
    </section>
  );
}
