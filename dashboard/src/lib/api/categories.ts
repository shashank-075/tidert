/**
 * TanStack Query hooks for the credential-category catalogue.
 *
 * Categories tag every credential with a tier (free / pro / enterprise
 * / custom) and carry the per-tier failure policy (fails_before_block,
 * default_cooldown_s, max_attempts) the gateway-go chat dispatcher
 * consults on every upstream error.
 *
 * Plans whitelist categories via the `allowed_categories` column so a
 * "free" plan only sees credentials in the "free" category, a "pro"
 * plan sees both, etc. Same model alias visible to everyone — the
 * routing layer picks the right credential per caller's plan.
 */

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";

export type CredentialCategory = {
  slug: string;
  name: string;
  description: string;
  display_order: number;
  /** Number of consecutive upstream failures before the picker marks a
   * credential in this category blocked. Free tier ships 1 (fail-fast). */
  fails_before_block: number;
  /** Seconds the credential stays blocked after the threshold trips.
   * Free tier ships 30s; enterprise ships 60s. */
  default_cooldown_s: number;
  /** Max number of credentials the chat dispatcher will try per request
   * before giving up. Free ships 10 (50 routes to play with); pro ships 3. */
  max_attempts: number;
  auto_race: boolean;
  first_token_timeout_ms: number;
  response_timeout_ms: number;
  race_after_ms: number;
  max_inflight: number;
  auth_block_s: number;
  out_of_credit_block_s: number;
};

export type CredentialCategoryInput = {
  slug: string;
  name: string;
  description?: string;
  display_order?: number;
  fails_before_block?: number;
  default_cooldown_s?: number;
  max_attempts?: number;
  auto_race?: boolean;
  first_token_timeout_ms?: number;
  response_timeout_ms?: number;
  race_after_ms?: number;
  max_inflight?: number;
  auth_block_s?: number;
  out_of_credit_block_s?: number;
};

export type CredentialCategoryPatch = Partial<Omit<CredentialCategoryInput, "slug">>;

const KEY = ["admin", "credential-categories"] as const;

export function useCredentialCategories() {
  return useQuery({
    queryKey: KEY,
    queryFn: () =>
      api<{ count: number; rows: CredentialCategory[] }>("/admin/credential-categories"),
    refetchInterval: 60_000,
    // The endpoint is gateway-go-only. A Python backend returns 404;
    // don't retry it (waste of bandwidth + console noise) and don't
    // bubble the error into UI components — they fall back to empty
    // category lists. Categories simply aren't exposed when the
    // backend is Python.
    retry: (failureCount, err) => {
      const status = (err as { status?: number } | null)?.status;
      if (status === 404) return false;
      return failureCount < 1;
    },
  });
}

export function useCreateCredentialCategory() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: CredentialCategoryInput) =>
      api<CredentialCategory>("/admin/credential-categories", { method: "POST", body }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
      qc.invalidateQueries({ queryKey: ["admin", "credentials"] });
      qc.invalidateQueries({ queryKey: ["plans"] });
    },
  });
}

export function usePatchCredentialCategory() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ slug, ...body }: { slug: string } & CredentialCategoryPatch) =>
      api<CredentialCategory>(`/admin/credential-categories/${encodeURIComponent(slug)}`, {
        method: "PATCH",
        body,
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
      qc.invalidateQueries({ queryKey: ["admin", "credentials"] });
      qc.invalidateQueries({ queryKey: ["plans"] });
    },
  });
}

export function useDeleteCredentialCategory() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (slug: string) =>
      api<{ deleted: boolean; slug: string }>(
        `/admin/credential-categories/${encodeURIComponent(slug)}`,
        { method: "DELETE" },
      ),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
      qc.invalidateQueries({ queryKey: ["admin", "credentials"] });
      qc.invalidateQueries({ queryKey: ["plans"] });
    },
  });
}
