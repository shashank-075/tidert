import { ReactNode } from 'react';
import { cn } from '@/lib/utils';

export function PageContainer({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn('mx-auto w-full max-w-7xl px-6 pb-6 pt-4', className)}>{children}</div>;
}

export function SectionHeader({
  eyebrow,
  title,
  label,
  description,
  action,
}: {
  eyebrow?: string;
  title?: string;
  label?: string;
  description?: string;
  action?: ReactNode;
}) {
  if (!title) {
    return (
      <>
        {label && <h2 className="sr-only">{label}</h2>}
        {action && <div className="mb-6 flex justify-end">{action}</div>}
      </>
    );
  }
  return (
    <div className="mb-4 flex items-end justify-between gap-4">
      <div className="min-w-0">
        {eyebrow && (
          <div className="mb-1 font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            {eyebrow}
          </div>
        )}
        <h2 className="text-xl font-semibold tracking-tight">{title}</h2>
        {description && <p className="mt-1 text-sm text-muted-foreground">{description}</p>}
      </div>
      {action}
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
        ? 'text-accent'
        : accent === 'warning'
          ? 'text-warning'
          : accent === 'destructive'
            ? 'text-destructive'
            : 'text-foreground';

  return (
    <div className="surface relative overflow-hidden rounded-lg p-4">
      <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">{label}</div>
      <div className={cn('mt-2 font-mono text-2xl font-semibold tabular-nums', accentClass)}>{value}</div>
      {delta}
      {hint && <div className="mt-1 text-xs text-muted-foreground">{hint}</div>}
      <div className="pointer-events-none absolute -right-6 -top-6 h-20 w-20 rounded-full bg-current opacity-[0.04]" />
    </div>
  );
}
