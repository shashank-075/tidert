import { useState } from "react";
import { Check, ThumbsDown, ThumbsUp, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useAddNote, useDeleteFeedback, useFeedbackSummary, useReviewFeedback, useTraceFeedback } from "@/lib/api/feedback";
import { useUserDirectory } from "@/lib/api/auth";
import type { Trace } from "@/lib/traces/tree";
import { cn } from "@/lib/utils";
import { Rating } from "./FeedbackView";

/** What users and reviewers said about this trace, and a form to add a reviewer's note on it or on the selected step. */
export function TraceFeedback({ trace, selected, onFocus }: { trace: Trace; selected?: string | null; onFocus: (id: string) => void }) {
  const q = useTraceFeedback(trace.id);
  const add = useAddNote(trace.id);
  const review = useReviewFeedback();
  const remove = useDeleteFeedback();
  const labels = Object.keys(useFeedbackSummary(24 * 30).data?.summary.labels ?? {});
  const users = useUserDirectory();
  const who = (id?: string) => (id ? users.data?.get(id)?.email || users.data?.get(id)?.display_name || id : "");
  const [score, setScore] = useState<number | undefined>(undefined);
  const [label, setLabel] = useState("");
  const [comment, setComment] = useState("");
  const [onStep, setOnStep] = useState(true);
  const step = selected ? trace.steps.get(selected) : undefined;
  const stepName = (id?: string) => {
    const s = id ? trace.steps.get(id) : undefined;
    return s ? [s.label, s.detail].filter(Boolean).join(" · ") : id;
  };
  const items = q.data?.items ?? [];
  const submit = () => {
    add.mutate(
      { score, label: label.trim() || undefined, comment: comment.trim() || undefined, span_id: step && onStep ? step.id : undefined },
      { onSuccess: () => { setScore(undefined); setLabel(""); setComment(""); } },
    );
  };
  return (
    <div className="space-y-4">
      {q.isLoading ? <p className="text-sm text-muted-foreground">Loading…</p>
        : q.error ? <p className="text-sm text-destructive">Could not load the feedback of this trace.</p>
        : !items.length ? <p className="text-sm text-muted-foreground">Nobody rated this trace yet. Your application sends its users' ratings with POST /v1/feedback; add a reviewer's note below.</p>
        : (
          <ul className="divide-y divide-border/60 rounded-lg border border-border">
            {items.map((x) => (
              <li key={x.id} className="flex gap-3 px-3 py-2.5 text-sm">
                <span className="pt-0.5"><Rating score={x.score} kind={x.kind} /></span>
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
                    <span className="text-foreground">{x.kind === "note" ? `Note by ${who(x.author)}` : `Rating from ${who(x.user_id) || "the user"}`}</span>
                    <span>{new Date(x.created_at).toLocaleString()}</span>
                    {x.label && <span className="rounded-full border border-border px-1.5 text-foreground">{x.label}</span>}
                    {x.span_id && <button type="button" onClick={() => onFocus(x.span_id!)} className="text-primary hover:underline">on {stepName(x.span_id)}</button>}
                    {x.reviewed_at && <span className="inline-flex items-center gap-0.5 text-emerald-400"><Check className="h-3 w-3" />reviewed</span>}
                  </div>
                  {x.comment && <p className="mt-1 whitespace-pre-wrap">{x.comment}</p>}
                </div>
                <div className="flex flex-none items-start gap-2 text-xs">
                  {x.kind === "feedback" && !x.reviewed_at && <button type="button" onClick={() => review.mutate({ id: x.id, reviewed: true })} className="text-primary hover:underline">Mark reviewed</button>}
                  {x.kind === "note" && <button type="button" onClick={() => remove.mutate(x.id)} aria-label="Delete this note" className="text-muted-foreground hover:text-destructive"><Trash2 className="h-3.5 w-3.5" /></button>}
                </div>
              </li>
            ))}
          </ul>
        )}

      <form className="space-y-2 rounded-lg border border-border p-3" onSubmit={(e) => { e.preventDefault(); submit(); }} aria-label="Add a note">
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span className="text-muted-foreground">This answer is</span>
          <button type="button" aria-pressed={score === 1} onClick={() => setScore(score === 1 ? undefined : 1)} className={cn("inline-flex items-center gap-1 rounded border px-2 py-1 text-xs", score === 1 ? "border-emerald-500/60 text-emerald-400" : "border-border text-muted-foreground")}><ThumbsUp className="h-3.5 w-3.5" />good</button>
          <button type="button" aria-pressed={score === -1} onClick={() => setScore(score === -1 ? undefined : -1)} className={cn("inline-flex items-center gap-1 rounded border px-2 py-1 text-xs", score === -1 ? "border-destructive/60 text-destructive" : "border-border text-muted-foreground")}><ThumbsDown className="h-3.5 w-3.5" />bad</button>
          <input aria-label="Label" list="feedback-labels" value={label} onChange={(e) => setLabel(e.target.value)} maxLength={64} placeholder="label, e.g. wrong recipient" className="h-8 w-56 rounded-md border border-input bg-background px-2 text-xs" />
          <datalist id="feedback-labels">{labels.map((l) => <option key={l} value={l} />)}</datalist>
          {step && (
            <label className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
              <input type="checkbox" checked={onStep} onChange={(e) => setOnStep(e.target.checked)} />
              on the selected step: <span className="text-foreground">{stepName(step.id)}</span>
            </label>
          )}
        </div>
        <textarea aria-label="Comment" value={comment} onChange={(e) => setComment(e.target.value)} maxLength={4000} rows={3} placeholder="What went wrong or right, and what should change" className="w-full rounded-md border border-input bg-background px-2 py-1.5 text-sm" />
        <div className="flex items-center gap-3">
          <Button type="submit" size="sm" disabled={add.isPending || (score == null && !label.trim() && !comment.trim())}>Add note</Button>
          {add.error && <span className="text-xs text-destructive">{add.error instanceof Error ? add.error.message : "The note was not saved."}</span>}
        </div>
      </form>
    </div>
  );
}
