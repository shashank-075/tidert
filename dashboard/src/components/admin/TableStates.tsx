/**
 * Standardised empty / loading / error states for admin tables.
 *
 * The dashboard had a mix of "Loading…" text, raw spinners, blank
 * panels and red error blobs, all hand-rolled. These small components
 * give every page the same look: a centred icon + headline + optional
 * description, all wrapped in the same border / spacing.
 *
 * Pure presentational, zero data fetching: drop in wherever a table
 * has no rows to render.
 */
import { AlertCircle, Inbox, Loader2 } from "lucide-react";

export function TableLoading({ rows = 5 }: { rows?: number }) {
  return (
    <div className="divide-y divide-border/30">
      {Array.from({ length: rows }).map((_, i) => (
        <div key={i} className="flex items-center gap-3 px-4 py-3">
          <div className="h-3.5 w-3.5 shrink-0 animate-pulse rounded-full bg-muted" />
          <div className="h-3.5 flex-1 animate-pulse rounded-md bg-muted" />
          <div className="h-3.5 w-16 animate-pulse rounded-md bg-muted" />
        </div>
      ))}
    </div>
  );
}

export function TableEmpty({
  title = "No data",
  description,
  icon: Icon = Inbox,
}: {
  title?: string;
  description?: string;
  icon?: React.ComponentType<{ className?: string }>;
}) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 px-6 py-10 text-center">
      <Icon className="h-6 w-6 text-muted-foreground/70" />
      <div className="text-xs font-medium text-muted-foreground">
        {title}
      </div>
      {description && (
        <div className="max-w-sm text-xs text-muted-foreground/80">
          {description}
        </div>
      )}
    </div>
  );
}

export function TableError({
  title = "Failed to load",
  description,
  onRetry,
}: {
  title?: string;
  description?: string;
  onRetry?: () => void;
}) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 px-6 py-10 text-center">
      <AlertCircle className="h-6 w-6 text-destructive" />
      <div className="text-xs font-medium text-destructive">
        {title}
      </div>
      {description && (
        <div className="max-w-sm text-xs text-muted-foreground">
          {description}
        </div>
      )}
      {onRetry && (
        <button
          onClick={onRetry}
          className="mt-2 rounded-md border border-border px-3 py-1 text-xs font-medium hover:bg-secondary"
        >
          Retry
        </button>
      )}
    </div>
  );
}

export function InlineSpinner({ label }: { label?: string }) {
  return (
    <div className="inline-flex items-center gap-2 text-xs text-muted-foreground">
      <Loader2 className="h-3.5 w-3.5 animate-spin" />
      {label || "Loading…"}
    </div>
  );
}
