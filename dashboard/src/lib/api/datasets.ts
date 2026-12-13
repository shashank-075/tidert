import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";

export type CaseReason = "manual" | "failure" | "report" | "bad_feedback" | "sample";

export type Dataset = {
  id: number;
  name: string;
  description: string;
  cases: number;
  complete_cases: number;
  cases_with_events: number;
  created_at: string;
  updated_at: string;
};

export type DatasetCase = {
  id: number;
  dataset_id: number;
  session_id: string;
  trace_id?: string;
  app_id?: string;
  user_id?: string;
  title: string;
  reason: CaseReason;
  note?: string;
  turns: number;
  tool_calls: number;
  complete: boolean;
  gaps: string[];
  source_cost_usd: number;
  events_bytes: number;
  created_at: string;
  frozen_at?: string;
};

export type CaseStep = { tool: string; call_id?: string; args: string; result: string; error?: boolean; missed?: boolean };

export type CaseTurn = {
  trace_id?: string;
  at: string;
  user: string;
  steps?: CaseStep[];
  answer: string;
  model?: string;
  model_calls: number;
  cost_usd: number;
  duration_ms: number;
};

export type CaseView = {
  format: string;
  source: { kind: string; session_id: string; app_id?: string; user_id?: string; models?: string[]; captured_at: string; complete: boolean; gaps?: string[] };
  turns: CaseTurn[];
};

export type NewCase = { session_id?: string; trace_id?: string; title?: string; reason: CaseReason; note?: string };

export const REASONS: { value: CaseReason; label: string }[] = [
  { value: "manual", label: "Picked by hand" },
  { value: "failure", label: "A step failed" },
  { value: "report", label: "The agent reported a problem" },
  { value: "bad_feedback", label: "A user rated it bad" },
  { value: "sample", label: "Sample of normal traffic" },
];

export const reasonLabel = (r: CaseReason) => REASONS.find((x) => x.value === r)?.label ?? r;

export function useDatasets() {
  return useQuery({ queryKey: ["datasets", "list"], queryFn: () => api<{ datasets: Dataset[] }>("/admin/datasets") });
}

export function useDataset(id: number) {
  return useQuery({ queryKey: ["datasets", "one", id], queryFn: () => api<Dataset>(`/admin/datasets/${id}`), enabled: id > 0 });
}

export function useDatasetCases(id: number, before: number | undefined) {
  const p = new URLSearchParams({ limit: "50" });
  if (before) p.set("before", String(before));
  return useQuery({
    queryKey: ["datasets", "cases", id, p.toString()],
    queryFn: () => api<{ items: DatasetCase[]; next_before?: number }>(`/admin/datasets/${id}/cases?${p.toString()}`),
    placeholderData: keepPreviousData,
    enabled: id > 0,
  });
}

export function useDatasetCase(dataset: number, id: number | undefined) {
  return useQuery({
    queryKey: ["datasets", "case", dataset, id],
    queryFn: () => api<{ case: DatasetCase; view: CaseView | null }>(`/admin/datasets/${dataset}/cases/${id}`),
    enabled: dataset > 0 && !!id,
  });
}

function useDatasetMutation<A, R>(fn: (a: A) => Promise<R>) {
  const qc = useQueryClient();
  return useMutation({ mutationFn: fn, onSuccess: () => qc.invalidateQueries({ queryKey: ["datasets"] }) });
}

export const useCreateDataset = () =>
  useDatasetMutation((d: { name: string; description: string }) => api<Dataset>("/admin/datasets", { method: "POST", body: d }));
export const useUpdateDataset = () =>
  useDatasetMutation(({ id, ...d }: { id: number; name?: string; description?: string }) => api<Dataset>(`/admin/datasets/${id}`, { method: "PATCH", body: d }));
export const useDeleteDataset = () => useDatasetMutation((id: number) => api<void>(`/admin/datasets/${id}`, { method: "DELETE" }));
export const useAddCase = () =>
  useDatasetMutation(({ dataset, ...c }: NewCase & { dataset: number }) => api<DatasetCase>(`/admin/datasets/${dataset}/cases`, { method: "POST", body: c }));
export const useDeleteCase = () =>
  useDatasetMutation(({ dataset, id }: { dataset: number; id: number }) => api<void>(`/admin/datasets/${dataset}/cases/${id}`, { method: "DELETE" }));
