import { ReactNode } from 'react';
import { appConfig } from '@/lib/appConfig';
import { cn } from '@/lib/utils';

export function PageContainer({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn('mx-auto w-full max-w-[1490px] px-8 pb-12 pt-6', className)}>{children}</div>;
}

export function SectionHeader({
  eyebrow,
  title,
  label,
  description,
  docs,
  action,
}: {
  eyebrow?: string;
  title?: string;
  label?: string;
  description?: string;
  docs?: string;
  action?: ReactNode;
}) {
  const base = appConfig().brand.docs_url;
  const docsHref = docs && base ? `${base.replace(/\/+$/, '')}/${docs}` : undefined;
  if (!title) {
    return (
      <>
        {label && <h2 className="sr-only">{label}</h2>}
        {action && <div className="mb-4 flex justify-end gap-2">{action}</div>}
      </>
    );
  }
  return (
    <div className="mb-6 flex items-start justify-between gap-4">
      <div className="min-w-0">
        {eyebrow && <div className="mb-1 text-xs font-medium text-muted-foreground">{eyebrow}</div>}
        <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
        {(description || docsHref) && (
          <p className="mt-1 text-sm text-muted-foreground">
            {description}
            {docsHref && (
              <>
                {description && " "}
                <a href={docsHref} target="_blank" rel="noreferrer" className="font-medium text-primary hover:underline">
                  Docs
                </a>
              </>
            )}
          </p>
        )}
      </div>
      {action && <div className="flex shrink-0 items-center gap-2">{action}</div>}
    </div>
  );
}

export function StatCard({
  label,
  value,
  hint,
  accent,
  delta,
}: {
  label: string;
  value: string | number;
  hint?: string;
  accent?: 'primary' | 'accent' | 'warning' | 'destructive';
  /** How the number moved since the previous period (a DeltaLine). */
  delta?: ReactNode;
}) {
  const accentClass =
    accent === 'primary'
      ? 'text-primary'
      : accent === 'accent'
        ? 'text-accent-foreground'
        : accent === 'warning'
          ? 'text-warning'
          : accent === 'destructive'
            ? 'text-destructive'
            : 'text-foreground';

  return (
    <div role="group" aria-label={label} className="surface rounded-xl p-4">
      <div className="text-xs font-medium text-muted-foreground">{label}</div>
      <div className={cn('mt-2 text-2xl font-semibold tabular-nums', accentClass)}>{value}</div>
      {delta}
      {hint && <div className="mt-1 text-xs text-muted-foreground">{hint}</div>}
    </div>
  );
}
