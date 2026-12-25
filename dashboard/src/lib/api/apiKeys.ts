/**
 * TanStack Query hooks for the gateway's personal API key surface
 * (``/v1/api-keys/*``). The dashboard uses these so a logged-in user
 * can mint, rotate and revoke their own ``sk-tide-*`` tokens
 * without leaving the UI.
 *
 * Notes:
 *   - Create / rotate return the FULL secret EXACTLY ONCE. The caller
 *     must surface it immediately (modal + copy button) — once the
 *     query result leaves React state the token is unrecoverable.
 *   - List + Stats never include the secret. Only the prefix (12-ish
 *     chars) for visual recognition.
 *   - Every mutation invalidates the list so the table reflects the
 *     new state on next render.
 */

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";

const KEY = ["api-keys"] as const;

// ── Types ─────────────────────────────────────────────────────────

export type ApiKey = {
  id: string;
  prefix: string;
  name: string;
  scopes: string[];
  last_used_at: string | null;
  expires_at: string | null;
  created_at: string;
};

// Create / rotate response. The `token` field is present here and
// HERE ONLY — subsequent reads omit it.
export type ApiKeyCreated = ApiKey & {
  token: string;
  // Rotate also carries the previous key id so the UI can confirm
  // which one was retired.
  replaces_key_id?: string;
};

export type ApiKeyCreateInput = {
  name?: string;
  scopes?: string[];
  // 0 = never expires. omit → server default (1 year). Cap is 5 years.
  expires_days?: number;
};

export type ApiKeyStats = {
  id: string;
  prefix: string;
  name?: string;
  scopes: string[];
  created_at: string;
  expires_at: string | null;
  revoked_at: string | null;
  last_used_at: string | null;
  period: string; // "30d"
  total_calls: number;
  total_tokens: number;
  total_cost_usd: number;
  by_provider: Array<{
    provider: string;
    calls: number;
    prompt_tokens: number;
    total_tokens: number;
    total_cost_usd: number;
  }>;
};

// ── Read ──────────────────────────────────────────────────────────

export function useApiKeys() {
  return useQuery({
    queryKey: KEY,
    queryFn: async () => {
      const resp = await api<{ data: ApiKey[] }>("/v1/api-keys");
      return resp.data;
    },
  });
}

export function useApiKeyStats(keyId: string | null) {
  return useQuery({
    queryKey: ["api-keys", keyId, "stats"],
    enabled: keyId !== null,
    queryFn: () => api<ApiKeyStats>(`/v1/api-keys/${encodeURIComponent(keyId!)}/stats`),
  });
}

// ── Mutations ─────────────────────────────────────────────────────

export function useCreateApiKey() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: ApiKeyCreateInput) =>
      api<ApiKeyCreated>("/v1/api-keys", { method: "POST", body }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
    },
  });
}

export function useRevokeApiKey() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (keyId: string) =>
      api<{ object: string; id: string }>(
        `/v1/api-keys/${encodeURIComponent(keyId)}`,
        { method: "DELETE" },
      ),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
    },
  });
}

export function useRotateApiKey() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (keyId: string) =>
      api<ApiKeyCreated>(
        `/v1/api-keys/${encodeURIComponent(keyId)}/rotate`,
        { method: "POST" },
      ),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: KEY });
    },
  });
}

// ── Helpers ───────────────────────────────────────────────────────

/** Available scopes, kept in sync with the gateway's validScopes map. */
export const AVAILABLE_SCOPES: { value: string; label: string; help: string }[] = [
  { value: "chat:write", label: "Chat write", help: "Chat, completions, responses, messages and embeddings; send traces and feedback" },
  { value: "embeddings:write", label: "Embeddings write", help: "POST /v1/embeddings only" },
  { value: "count_tokens:write", label: "Count tokens", help: "POST /v1/count_tokens and /v1/messages/count_tokens" },
  { value: "models:read", label: "Models read", help: "GET /v1/models" },
  { value: "usage:read", label: "Usage read", help: "Your own usage, quota, traces and feedback" },
  { value: "audio:write", label: "Audio write", help: "POST /v1/audio/{transcriptions,speech,translations}" },
  { value: "images:write", label: "Images write", help: "POST /v1/images/{generations,edits}" },
  { value: "videos:write", label: "Videos write", help: "POST /v1/videos/generations" },
  { value: "realtime:write", label: "Realtime write", help: "GET /v1/realtime (WebSocket duplex voice)" },
  { value: "decisions:write", label: "Decisions write", help: "POST /v1/decisions (decision models such as clef-flash)" },
  { value: "evals:run", label: "Run replays", help: "/v1/evals/* only: a replay runner claims the runs started from the dashboard and reports their results" },
  { value: "keys:read", label: "Keys read", help: "List your API keys (rare on programmatic keys)" },
  { value: "keys:manage", label: "Keys manage", help: "Create / revoke / rotate keys (rare; usually session-only)" },
];

export const DEFAULT_SCOPES = ["chat:write", "models:read"];

// ── Admin surface ─────────────────────────────────────────────────

export type AdminApiKey = {
  id: string;
  user_id: string;
  prefix: string;
  name: string;
  scopes: string[];
  last_used_at: string | null;
  expires_at: string | null;
  created_at: string;
  revoked_at: string | null;
  total_calls: number;
  total_tokens: number;
  total_cost_usd: number;
};

export type AdminApiKeysQuery = {
  include_revoked?: boolean;
  user_id?: string;
};

const ADMIN_KEY = ["admin", "api-keys"] as const;

export function useAdminApiKeys(q?: AdminApiKeysQuery) {
  const params = new URLSearchParams();
  if (q?.include_revoked) params.set("include_revoked", "true");
  if (q?.user_id) params.set("user_id", q.user_id);
  const qs = params.toString();
  return useQuery({
    queryKey: [...ADMIN_KEY, qs],
    queryFn: async () => {
      const resp = await api<{ data: AdminApiKey[] }>(
        `/admin/api-keys${qs ? `?${qs}` : ""}`,
      );
      return resp.data;
    },
  });
}

export function useAdminRevokeApiKey() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (keyId: string) =>
      api<{ object: string; id: string; deleted: boolean }>(
        `/admin/api-keys/${encodeURIComponent(keyId)}`,
        { method: "DELETE" },
      ),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ADMIN_KEY });
    },
  });
}
