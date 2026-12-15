import { useState } from "react";
import { Link } from "react-router-dom";
import { Check, MessageSquareText, ThumbsDown, ThumbsUp, Undo2 } from "lucide-react";
import { AddToDataset } from "@/components/admin/AddToDataset";
import { Pager } from "@/components/admin/Pager";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { useFeedbackList, useFeedbackSummary, useReviewFeedback, type Feedback, type FeedbackFilter } from "@/lib/api/feedback";
import { useUserDirectory } from "@/lib/api/auth";
import { cn } from "@/lib/utils";
import { previousKept, type Period } from "@/lib/period";
import { DeltaLine } from "@/components/admin/PeriodControl";
import { delta, type Better } from "@/lib/delta";

const FILTERS: { value: string; label: string; f: FeedbackFilter }[] = [
  { value: "to_review", label: "To review", f: { rating: "negative", status: "to_review" } },
  { value: "negative", label: "Bad", f: { rating: "negative", kind: "feedback" } },
  { value: "positive", label: "Good", f: { rating: "positive", kind: "feedback" } },
  { value: "notes", label: "Reviewers' notes", f: { kind: "note" } },
  { value: "all", label: "All", f: {} },
];

export function Rating({ score, kind }: { score?: number; kind: Feedback["kind"] }) {
  if (score != null && score > 0) return <ThumbsUp className="h-4 w-4 text-emerald-400" aria-label="Good" />;
  if (score != null && score < 0) return <ThumbsDown className="h-4 w-4 text-destructive" aria-label="Bad" />;
  return kind === "note" ? <MessageSquareText className="h-4 w-4 text-sky-400" aria-label="Note" /> : <span className="text-xs text-muted-foreground">—</span>;
}

function LabelEditor({ f }: { f: Feedback }) {
  const review = useReviewFeedback();
  const [value, setValue] = useState(f.label ?? "");
  const save = () => {
    if (value.trim() !== (f.label ?? "")) review.mutate({ id: f.id, label: value.trim() });
  };
  return (
    <input
      aria-label="Label"
      value={value}
      onChange={(e) => setValue(e.target.value)}
      onBlur={save}
      onKeyDown={(e) => e.key === "Enter" && (e.currentTarget as HTMLInputElement).blur()}
      placeholder="add a label"
      maxLength={64}
      className="h-7 w-full rounded border border-transparent bg-transparent px-1.5 text-xs hover:border-input focus:border-input focus:outline-none"
    />
  );
}

/** Users' ratings and reviewers' notes, with the queue of bad ratings nobody has looked at yet. */
export function FeedbackView({ period }: { period: Period }) {
  const [filter, setFilter] = useState("to_review");
  const [cursors, setCursors] = useState<string[]>([]);
  const f = FILTERS.find((x) => x.value === filter)!.f;
  const sum = useFeedbackSummary(period.span);
  const sumBefore = useFeedbackSummary(period.previous.span, period.compare);
  const q = useFeedbackList(period.span, { ...f, before: cursors.at(-1) });
  const review = useReviewFeedback();
  const users = useUserDirectory();
  const who = (id?: string) => (id ? users.data?.get(id)?.email || users.data?.get(id)?.display_name || id : "");
  const s = sum.data?.summary;
  const b = period.compare && previousKept(period, sum.data?.kept_from_ns) ? sumBefore.data?.summary : undefined;
  const tiles: { label: string; value?: number; before?: number; better: Better; tone: string }[] = [
    { label: "Good", value: s?.positive, before: b?.positive, better: "up", tone: "text-emerald-400" },
    { label: "Bad", value: s?.negative, before: b?.negative, better: "down", tone: "text-destructive" },
    { label: "Bad, not reviewed", value: s?.to_review, before: b?.to_review, better: "down", tone: s?.to_review ? "text-amber-400" : "" },
    { label: "Reviewers' notes", value: s?.notes, before: b?.notes, better: "neutral", tone: "text-sky-400" },
  ];
  const labels = Object.entries(s?.labels ?? {}).sort((a, b) => b[1] - a[1]).slice(0, 8);
  const items = q.data?.items ?? [];
  return (
    <div className="space-y-3">
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        {tiles.map((t) => (
          <div key={t.label} className="rounded-xl border border-border bg-card px-4 py-3">
            <div className="text-xs text-muted-foreground">{t.label}</div>
            <div className={cn("mt-0.5 text-xl font-semibold tabular-nums", t.tone)}>{t.value ?? "…"}</div>
            <DeltaLine period={period} {...delta(t.value, t.before, { better: t.better })} />
          </div>
        ))}
      </div>
      {labels.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
          <span>Labels</span>
          {labels.map(([l, n]) => <span key={l} className="rounded-full border border-border px-2 py-0.5 text-foreground">{l} <span className="text-muted-foreground">{n}</span></span>)}
        </div>
      )}
      <div className="overflow-hidden rounded-xl border border-border bg-card">
        <div className="flex items-center justify-between border-b border-border px-4 py-2 text-xs">
          <span className="text-muted-foreground">Ratings sent by your application (POST /v1/feedback) and notes written here</span>
          <div role="radiogroup" aria-label="Show" className="flex gap-1">
            {FILTERS.map((x) => (
              <button key={x.value} type="button" role="radio" aria-checked={filter === x.value} onClick={() => { setFilter(x.value); setCursors([]); }}
                className={cn("rounded px-2 py-1", filter === x.value ? "bg-muted text-foreground" : "text-muted-foreground hover:text-foreground")}>
                {x.label}
              </button>
            ))}
          </div>
        </div>
        {q.isLoading ? <TableLoading rows={5} />
          : q.error ? <TableError title="Could not load the feedback" description={q.error instanceof Error ? q.error.message : "The gateway did not answer."} onRetry={() => q.refetch()} />
          : !items.length ? (
            <TableEmpty
              title={filter === "to_review" ? "Nothing left to review" : "No feedback in this window"}
              description="Your application sends its users' ratings with POST /v1/feedback {trace_id or session_id, score: -1 | 0 | 1, comment}. Reviewers add notes from a trace's Feedback tab."
            />
          ) : (
            <table className="w-full table-fixed text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <th className="w-36 px-3 py-2 font-normal">When</th>
                  <th className="w-14 px-3 py-2 font-normal">Rating</th>
                  <th className="px-3 py-2 font-normal">Comment</th>
                  <th className="w-40 px-3 py-2 font-normal">Label</th>
                  <th className="w-48 px-3 py-2 font-normal">From · user</th>
                  <th className="w-32 px-3 py-2 font-normal">Conversation</th>
                  <th className="w-44 px-3 py-2" />
                </tr>
              </thead>
              <tbody>
                {items.map((x) => (
                  <tr key={x.id} className="border-b border-border/60 align-top hover:bg-muted/30">
                    <td className="whitespace-nowrap px-3 py-2 text-xs tabular-nums">{new Date(x.created_at).toLocaleString()}</td>
                    <td className="px-3 py-2"><Rating score={x.score} kind={x.kind} /></td>
                    <td className="px-3 py-2">{x.comment ? <span className="line-clamp-3 whitespace-pre-wrap">{x.comment}</span> : <span className="text-xs italic text-muted-foreground">no comment</span>}{x.span_id && <span className="mt-0.5 block font-mono text-[11px] text-muted-foreground">on step {x.span_id}</span>}</td>
                    <td className="px-2 py-1.5"><LabelEditor key={`${x.id}:${x.label ?? ""}`} f={x} /></td>
                    <td className="px-3 py-2 text-xs">
                      <span className="block truncate">{x.kind === "note" ? `note by ${who(x.author)}` : "the application"}</span>
                      <span className="block truncate text-muted-foreground" title={x.user_id}>{who(x.user_id) || "unknown user"}{x.app_id ? ` · ${x.app_id}` : ""}</span>
                    </td>
                    <td className="truncate px-3 py-2 font-mono text-xs">{x.session_id ? <Link to={`/sessions/${encodeURIComponent(x.session_id)}`} className="hover:underline">{x.session_id}</Link> : "—"}</td>
                    <td className="whitespace-nowrap px-3 py-2 text-right text-xs">
                      <Link to={`/traces/${x.trace_id}${x.span_id ? `?step=${x.span_id}` : ""}`} className="text-primary hover:underline">Open trace</Link>
                      <span className="ml-3 text-muted-foreground"><AddToDataset sessionId={x.session_id || undefined} traceId={x.session_id ? undefined : x.trace_id} reason={(x.score ?? 0) < 0 ? "bad_feedback" : "manual"} label="Dataset" /></span>
                      {x.kind === "feedback" && (
                        x.reviewed_at
                          ? <button type="button" onClick={() => review.mutate({ id: x.id, reviewed: false })} className="ml-3 inline-flex items-center gap-1 text-muted-foreground hover:text-foreground" title={`Reviewed by ${who(x.reviewed_by)}`}><Undo2 className="h-3 w-3" />Reviewed</button>
                          : <button type="button" onClick={() => review.mutate({ id: x.id, reviewed: true })} className="ml-3 inline-flex items-center gap-1 text-primary hover:underline"><Check className="h-3 w-3" />Mark reviewed</button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        {(cursors.length > 0 || q.data?.next_before) && (
          <Pager
            page={cursors.length + 1}
            hasPrevious={cursors.length > 0}
            hasNext={!!q.data?.next_before}
            loading={q.isFetching}
            onPrevious={() => setCursors(cursors.slice(0, -1))}
            onNext={() => q.data?.next_before && setCursors([...cursors, q.data.next_before])}
          />
        )}
      </div>
    </div>
  );
}
