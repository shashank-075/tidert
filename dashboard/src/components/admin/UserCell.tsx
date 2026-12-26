/**
 * Drop-in replacement for every table cell that used to render a raw
 * ``user_id`` UUID. Resolves the id against the cached user directory
 * (one batch /auth/admin/users call shared across the whole React
 * tree) and renders the friendliest available label:
 *
 *   1. email
 *   2. display_name
 *   3. truncated UUID (fallback when the user can't be located,
 *      e.g. deleted from auth but still referenced in usage_events)
 *
 * Cells are always clickable, routing to /users/<user_id>. The
 * tooltip carries the full UUID so an operator can still copy it
 * when needed.
 *
 * NEVER hits the gateway: the lookup goes straight to the auth
 * service via TanStack Query's cache. Zero per-row overhead, no DB
 * join, no slowdown on the gateway.
 */
import * as React from "react";
import { Link } from "react-router-dom";
import { useUserDirectory } from "@/lib/api/auth";

type Variant = "email" | "compact";

export function UserCell({
  user_id,
  variant = "email",
  className = "",
  fallback,
}: {
  user_id: string | null | undefined;
  /**
   * ``email`` (default): full email shown, wraps on overflow.
   * ``compact``: truncates to fit narrow columns (uses [css ellipsis]).
   */
  variant?: Variant;
  className?: string;
  /** Custom fallback when the user can't be resolved (default: truncated UUID). */
  fallback?: React.ReactNode;
}) {
  const dir = useUserDirectory();

  if (!user_id) {
    return (
      <span className={`font-mono text-xs text-muted-foreground ${className}`}>
        —
      </span>
    );
  }

  // While the directory is loading, show a placeholder rather than
  // the bare UUID so the layout doesn't jump when the email arrives.
  if (dir.isLoading) {
    return (
      <span
        className={`inline-block h-3.5 w-24 animate-pulse rounded-md bg-muted ${className}`}
        aria-label="loading user"
      />
    );
  }

  const user = dir.data?.get(user_id);
  const label =
    user?.email ||
    user?.display_name ||
    (fallback as string | undefined) ||
    `${user_id.slice(0, 8)}…`;

  const baseClasses =
    variant === "compact"
      ? "block truncate max-w-[180px] hover:text-foreground"
      : "hover:text-foreground hover:underline";

  return (
    <Link
      to={`/users/${user_id}`}
      title={
        user
          ? `${user.email ?? user.display_name ?? "(no email)"}  ·  ${user_id}`
          : user_id
      }
      className={`text-xs text-foreground/80 ${baseClasses} ${className}`}
    >
      {label}
    </Link>
  );
}
