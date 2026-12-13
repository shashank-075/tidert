import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";

export type RunStatus = "queued" | "running" | "done" | "stopped" | "failed";
export type CaseStatus = "pending" | "running" | "done" | "failed" | "skipped";
export type ReplayMode = "recorded" | "live";

export type EvalRun = {
  id: number;
  dataset_id: number;
  dataset_name: string;
  name: string;
  mode: ReplayMode;
  model?: string;
  from_message: number;
  messages: number;
  budget_usd: number;
  estimate_usd: number;
  spent_usd: number;
  status: RunStatus;
  stop_requested: boolean;
  error?: string;
  runner?: string;
  created_by?: string;
  cases: number;
  done: number;
  failed: number;
  experiment: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
};

export type EvalResult = {
  case_id: number;
  position: number;
  title: string;
  source_session_id: string;
  estimate_usd: number;
  status: CaseStatus;
  replay_session_id?: string;
  spent_usd: number;
  verdicts: Record<string, number>;
  matches: Record<string, number>;
  message_starts?: number[];
  message_durations_ms?: number[];
  error?: string;
  started_at?: string;
  finished_at?: string;
};

export type CaseEstimate = {
  case_id: number;
  title: string;
  session_id: string;
  from_message: number;
  messages: number;
  of_messages: number;
  tokens_in: number;
  tokens_out: number;
  usd: number;
  method: "model_prices" | "original_rate" | "original_cost" | "unpriced";
};

export type Estimation = { cases: CaseEstimate[]; total_usd: number; unpriced: number };

export type ToolUse = { name: string; calls: number; tokens: number };

export type Usage = {
  measured: boolean;
  estimated?: boolean;
  calls: number;
  tokens_in: number;
  tokens_out: number;
  cache_read_tokens: number;
  peak_context_tokens: number;
  cost_usd: number;
  compaction_usd: number;
  duration_ms: number;
  tools?: ToolUse[];
};

export type MessageComparison = { n: number; at: string; original: Usage; replay?: Usage };

export type Comparison = {
  result: EvalResult;
  messages: MessageComparison[];
  original: Usage;
  replay: Usage;
  compared_messages: number;
};

export type NewRun = { dataset_id: number; name: string; mode: ReplayMode; model: string; from_message: number; messages: number; budget_usd: number };

export const isActive = (s: RunStatus) => s === "queued" || s === "running";

export function useEstimate(dataset: number, model: string, from: number, messages: number) {
  const p = new URLSearchParams({ dataset_id: String(dataset), model, from_message: String(from), messages: String(messages) });
  return useQuery({
    queryKey: ["evals", "estimate", p.toString()],
    queryFn: () => api<Estimation>(`/admin/evals/estimate?${p.toString()}`),
    enabled: dataset > 0 && messages >= 0,
    placeholderData: keepPreviousData,
  });
}

export function useRuns(before: number | undefined) {
  const p = new URLSearchParams({ limit: "20" });
  if (before) p.set("before", String(before));
  return useQuery({
    queryKey: ["evals", "runs", p.toString()],
    queryFn: () => api<{ items: EvalRun[]; next_before?: number }>(`/admin/evals/runs?${p.toString()}`),
    placeholderData: keepPreviousData,
    refetchInterval: (q) => (q.state.data?.items.some((r) => isActive(r.status)) ? 5_000 : false),
  });
}

export function useRun(id: number) {
  return useQuery({
    queryKey: ["evals", "run", id],
    queryFn: () => api<{ run: EvalRun; results: EvalResult[] }>(`/admin/evals/runs/${id}`),
    enabled: id > 0,
    refetchInterval: (q) => (q.state.data && isActive(q.state.data.run.status) ? 5_000 : false),
  });
}

export function useComparison(run: number, caseID: number | undefined, live: boolean) {
  return useQuery({
    queryKey: ["evals", "compare", run, caseID],
    queryFn: () => api<Comparison>(`/admin/evals/runs/${run}/cases/${caseID}`),
    enabled: run > 0 && !!caseID,
    refetchInterval: live ? 10_000 : false,
  });
}

export function useStartRun() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (r: NewRun) => api<EvalRun>("/admin/evals/runs", { method: "POST", body: r }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["evals"] }),
  });
}

export function useStopRun() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: number) => api<EvalRun>(`/admin/evals/runs/${id}/stop`, { method: "POST" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["evals"] }),
  });
}
