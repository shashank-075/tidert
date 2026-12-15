import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";
import { spanKey, spanQuery, type Span } from "@/lib/period";

export type ExperimentSummary = { experiment: string; variants: number; calls: number; sessions: number; cost_usd: number; first_at: string; last_at: string };

export type VariantStats = {
  variant: string;
  versions: string[] | null;
  calls: number;
  messages: number;
  sessions: number;
  cost_usd: number;
  cost_per_message_usd: number;
  prompt_tokens: number;
  completion_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cache_read_share: number;
  errors: number;
  peak_prompt_tokens: number;
  latency_p50_ms: number;
  latency_p95_ms: number;
};

export type SessionVariant = { session_id: string; source_session_id?: string; variant: string; calls: number; messages: number; cost_usd: number; peak_prompt_tokens: number; errors: number };

export type Experiment = { experiment: string; variants: VariantStats[]; sessions: SessionVariant[] };

export type VersionPoint = { version: string; day: string; calls: number; messages: number; cost_usd: number; cost_per_message_usd: number; cache_read_share: number; errors: number; latency_avg_ms: number };

export function useExperiments(span: Span) {
  return useQuery({ queryKey: ["experiments", spanKey(span)], queryFn: () => api<{ experiments: ExperimentSummary[] }>(`/admin/experiments?${spanQuery(span)}`), refetchInterval: 30_000 });
}

export function useExperiment(name: string) {
  return useQuery({ queryKey: ["experiment", name], queryFn: () => api<Experiment>(`/admin/experiments/${encodeURIComponent(name)}`), enabled: !!name, refetchInterval: 15_000 });
}

export function useVersionTrend(span: Span) {
  return useQuery({ queryKey: ["usage", "versions", spanKey(span)], queryFn: () => api<{ points: VersionPoint[] }>(`/admin/usage/versions?${spanQuery(span)}`), refetchInterval: 60_000 });
}

export function useAddToExperiment() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { experiment: string; session_id: string; variant: string; source_session_id?: string }) =>
      api<{ experiment: string; variant: string }>(`/admin/experiments/${encodeURIComponent(v.experiment)}/sessions`, {
        method: "POST",
        body: { session_id: v.session_id, variant: v.variant, source_session_id: v.source_session_id ?? "" },
      }),
    onSuccess: (_d, v) => {
      void qc.invalidateQueries({ queryKey: ["experiments"] });
      void qc.invalidateQueries({ queryKey: ["experiment", v.experiment] });
    },
  });
}
