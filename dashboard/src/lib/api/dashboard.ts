/**
 * TanStack Query hooks for the v2 dashboard endpoints (agent runs,
 * usage events, quota state). Each hook hits one Postgres view via
 * the gateway's read-only admin route.
 *
 * The "agents running" hook polls every 3s so the live panel feels
 * real time; everything else is on the standard 60s cadence.
 */

import { useQuery } from "@tanstack/react-query";
import { api } from "./client";

export type UserQuotaState = {
  user_id: string;
  plan_id: string | null;
  plan_name: string | null;
  effective_quota_def: Record<string, unknown> | null;
  blocked_until: string | null;
  block_reason: string | null;
  block_metric: string | null;
  counters: Record<string, number> | null;
};

export type UsageTopUserMonth = {
  user_id: string;
  event_count: number;
  tokens_month: number;
  cost_month_usd: number;
  avg_latency_ms: number | null;
  last_event_at: string;
};

export function useUserQuotaState(userId: string | null | undefined) {
  return useQuery({
    queryKey: ["users", "quota-state", userId],
    queryFn: () =>
      api<UserQuotaState>(
        `/admin/users/${encodeURIComponent(userId as string)}/quota-state`,
      ),
    enabled: Boolean(userId),
    refetchInterval: 30_000,
  });
}

export function useUsageTopUsersMonth() {
  return useQuery({
    queryKey: ["usage", "top-users-month"],
    queryFn: () =>
      api<{ count: number; rows: UsageTopUserMonth[] }>(
        "/admin/usage/top-users-month",
      ),
    refetchInterval: 60_000,
  });
}
