import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";
import { tracesDisabled } from "./traces";
import { spanKey, spanQuery, traceSpan, type Span } from "@/lib/period";

export type Feedback = {
  id: number;
  trace_id: string;
  span_id?: string;
  kind: "feedback" | "note";
  score?: number;
  label?: string;
  comment?: string;
  author: string;
  user_id?: string;
  session_id?: string;
  app_id?: string;
  created_at: string;
  reviewed_at?: string;
  reviewed_by?: string;
};

export type FeedbackFilter = { rating?: "negative" | "positive"; status?: "to_review" | "reviewed"; kind?: "feedback" | "note"; label?: string; before?: string; limit?: number };

export type FeedbackSummary = { positive: number; negative: number; notes: number; to_review: number; labels: Record<string, number>; per_day: Record<string, Record<string, number>> };

/** One page of users' ratings and reviewers' notes, newest first. */
export function useFeedbackList(when: number | Span, f: FeedbackFilter) {
  const p = new URLSearchParams(spanQuery(traceSpan(when)));
  p.set("limit", String(f.limit ?? 20));
  for (const k of ["rating", "status", "kind", "label", "before"] as const) if (f[k]) p.set(k, String(f[k]));
  return useQuery({
    queryKey: ["feedback", "list", p.toString()],
    queryFn: () => api<{ items: Feedback[]; next_before?: string }>(`/admin/feedback?${p.toString()}`),
    placeholderData: keepPreviousData,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

export function useFeedbackSummary(when: number | Span, enabled = true) {
  const span = traceSpan(when);
  return useQuery({
    queryKey: ["feedback", "summary", spanKey(span)],
    enabled,
    queryFn: () => api<{ hours: number; from_ns?: number; kept_from_ns?: number; summary: FeedbackSummary }>(`/admin/feedback/summary?${spanQuery(span)}`),
    refetchInterval: 60_000,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

/** Everything said about one trace: users' ratings and reviewers' notes. */
export function useTraceFeedback(traceId: string) {
  return useQuery({
    queryKey: ["feedback", "trace", traceId],
    queryFn: () => api<{ items: Feedback[] }>(`/admin/traces/${encodeURIComponent(traceId)}/feedback?limit=200`),
    enabled: /^[0-9a-f]{32}$/.test(traceId),
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

export function useAddNote(traceId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (note: { span_id?: string; score?: number; label?: string; comment?: string }) =>
      api<Feedback>(`/admin/traces/${encodeURIComponent(traceId)}/feedback`, { method: "POST", body: note }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["feedback"] }),
  });
}

export function useReviewFeedback() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...body }: { id: number; reviewed?: boolean; label?: string }) => api<Feedback>(`/admin/feedback/${id}`, { method: "PATCH", body }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["feedback"] }),
  });
}

export function useDeleteFeedback() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: number) => api<void>(`/admin/feedback/${id}`, { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["feedback"] }),
  });
}
