import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";

export type AlertKind = "failures" | "cost" | "reports" | "bad_feedback";
export type ChannelKind = "webhook" | "slack" | "telegram";

export type AlertRule = {
  id: number;
  name: string;
  kind: AlertKind;
  threshold: number;
  window_minutes: number;
  app_id?: string;
  channel_id: number;
  repeat_minutes: number;
  enabled: boolean;
  state: "ok" | "firing";
  value: number;
  checked_at?: string;
  fired_at?: string;
  created_at: string;
};

export type AlertChannel = { id: number; name: string; kind: ChannelKind; target?: string; hint: string; created_at: string };

export type AlertEvent = { id: number; rule_id: number; channel_id: number; at: string; kind: "fired" | "new" | "still_firing" | "resolved"; value: number; message: string; delivered: boolean; error?: string };

export type AlertsOverview = { rules: AlertRule[]; channels: AlertChannel[]; interval_seconds: number; can_add_channels: boolean; traces_enabled: boolean; dashboard_linked: boolean };

export type RuleInput = Pick<AlertRule, "name" | "kind" | "threshold" | "window_minutes" | "channel_id" | "repeat_minutes"> & { app_id: string; enabled?: boolean };

export function useAlerts() {
  return useQuery({ queryKey: ["alerts", "overview"], queryFn: () => api<AlertsOverview>("/admin/alerts"), refetchInterval: 30_000 });
}

export function useAlertEvents(ruleId: number | undefined, before: string | undefined) {
  const p = new URLSearchParams({ limit: "20" });
  if (ruleId) p.set("rule_id", String(ruleId));
  if (before) p.set("before", before);
  return useQuery({
    queryKey: ["alerts", "events", p.toString()],
    queryFn: () => api<{ items: AlertEvent[]; next_before?: string }>(`/admin/alerts/events?${p.toString()}`),
    placeholderData: keepPreviousData,
    refetchInterval: 30_000,
  });
}

function useAlertMutation<A, R>(fn: (a: A) => Promise<R>) {
  const qc = useQueryClient();
  return useMutation({ mutationFn: fn, onSuccess: () => qc.invalidateQueries({ queryKey: ["alerts"] }) });
}

export const useAddChannel = () =>
  useAlertMutation((c: { name: string; kind: ChannelKind; target: string; secret: string }) => api<AlertChannel>("/admin/alerts/channels", { method: "POST", body: c }));
export const useDeleteChannel = () => useAlertMutation((id: number) => api<void>(`/admin/alerts/channels/${id}`, { method: "DELETE" }));
export const useTestChannel = () =>
  useMutation({ mutationFn: (id: number) => api<{ delivered: boolean; error?: string }>(`/admin/alerts/channels/${id}/test`, { method: "POST" }) });
export const useAddRule = () => useAlertMutation((r: RuleInput) => api<AlertRule>("/admin/alerts/rules", { method: "POST", body: r }));
export const useUpdateRule = () =>
  useAlertMutation(({ id, ...r }: Partial<RuleInput> & { id: number }) => api<AlertRule>(`/admin/alerts/rules/${id}`, { method: "PATCH", body: r }));
export const useDeleteRule = () => useAlertMutation((id: number) => api<void>(`/admin/alerts/rules/${id}`, { method: "DELETE" }));
export const useCheckRule = () => useAlertMutation((id: number) => api<AlertRule>(`/admin/alerts/rules/${id}/check`, { method: "POST" }));
