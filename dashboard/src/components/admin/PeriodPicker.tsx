import { cn } from "@/lib/utils";

export const ALL_TIME_DAYS = 3650;

export const PERIODS: { days: number; label: string }[] = [
  { days: 1, label: "24 h" },
  { days: 7, label: "7 days" },
  { days: 30, label: "30 days" },
  { days: 90, label: "90 days" },
  { days: 365, label: "1 year" },
  { days: ALL_TIME_DAYS, label: "All time" },
];

export function periodPhrase(days: number): string {
  if (days >= ALL_TIME_DAYS) return "all time";
  if (days === 1) return "last 24 h";
  return `last ${periodLabel(days)}`;
}

export function periodLabel(days: number): string {
  return PERIODS.find((p) => p.days === days)?.label ?? `${days} days`;
}

/** The one period control of the dashboard: the same choices on every page, from a day to everything the gateway kept. */
export function PeriodPicker({ days, onChange, from = 1 }: { days: number; onChange: (days: number) => void; from?: number }) {
  return (
    <div className="flex flex-wrap gap-1" role="group" aria-label="Period">
      {PERIODS.filter((p) => p.days >= from).map((p) => (
        <button
          key={p.days}
          type="button"
          onClick={() => onChange(p.days)}
          aria-pressed={days === p.days}
          className={cn(
            "rounded-md border px-3 py-1 font-mono text-xs",
            days === p.days ? "border-primary bg-primary/10 text-primary" : "border-border text-muted-foreground hover:text-foreground",
          )}
        >
          {p.label}
        </button>
      ))}
    </div>
  );
}
