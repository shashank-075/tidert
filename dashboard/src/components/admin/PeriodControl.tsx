import { useState, type ReactNode } from "react";
import type { DateRange } from "react-day-picker";
import { ArrowDownRight, ArrowUpRight, CalendarRange, Minus } from "lucide-react";
import { Calendar } from "@/components/ui/calendar";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import type { Change } from "@/lib/delta";
import { PRESETS, usePeriod, type Period, type PresetId } from "@/lib/period";
import { cn } from "@/lib/utils";

/**
 * The period of a page: a preset, or any interval picked on a calendar, and whether the cards compare it with the
 * period of the same length just before. The choice lives in the URL.
 */
export function PeriodControl({
  control,
  presets = ["24h", "7d", "30d", "90d", "1y", "all"],
  compact = false,
}: {
  control: ReturnType<typeof usePeriod>;
  presets?: PresetId[];
  compact?: boolean;
}) {
  const { period, setPreset, setRange, setCompare } = control;
  const [open, setOpen] = useState(false);
  const [range, setRangeDraft] = useState<DateRange | undefined>(period.id === "custom" ? { from: period.from, to: new Date(period.to.getTime() - 1) } : undefined);
  const h = compact ? "h-7" : "h-[34px]";
  return (
    <div className="flex flex-wrap items-center gap-2">
      <div role="group" aria-label="Period" className={cn("inline-flex items-center rounded-md border border-border p-0.5", h)}>
        {PRESETS.filter((p) => presets.includes(p.id)).map((p) => (
          <button
            key={p.id}
            type="button"
            aria-pressed={period.id === p.id}
            onClick={() => setPreset(p.id)}
            className={cn("h-full rounded-md px-2.5 text-[13px] font-medium", period.id === p.id ? "bg-accent text-foreground" : "text-muted-foreground hover:text-foreground")}
          >
            {p.label}
          </button>
        ))}
        <Popover open={open} onOpenChange={setOpen}>
          <PopoverTrigger asChild>
            <button
              type="button"
              aria-pressed={period.id === "custom"}
              className={cn("inline-flex h-full items-center gap-1.5 rounded-md px-2.5 text-[13px] font-medium", period.id === "custom" ? "bg-accent text-foreground" : "text-muted-foreground hover:text-foreground")}
            >
              <CalendarRange className="h-3.5 w-3.5" />
              {period.id === "custom" ? period.label : "Custom"}
            </button>
          </PopoverTrigger>
          <PopoverContent align="end" className="w-auto p-0">
            <Calendar mode="range" numberOfMonths={2} selected={range} onSelect={setRangeDraft} defaultMonth={range?.from ?? new Date(Date.now() - 30 * 86_400_000)} disabled={{ after: new Date() }} />
            <div className="flex items-center justify-between gap-3 border-t border-border px-3 py-2 text-xs">
              <span className="text-muted-foreground">
                {range?.from ? `${range.from.toLocaleDateString([], { day: "numeric", month: "short" })} – ${(range.to ?? range.from).toLocaleDateString([], { day: "numeric", month: "short", year: "numeric" })}` : "Pick the first and the last day"}
              </span>
              <button
                type="button"
                disabled={!range?.from}
                onClick={() => {
                  if (!range?.from) return;
                  setRange(range.from, range.to ?? range.from);
                  setOpen(false);
                }}
                className="rounded-md bg-foreground px-3 py-1 font-medium text-background disabled:opacity-40"
              >
                Apply
              </button>
            </div>
          </PopoverContent>
        </Popover>
      </div>
      {period.id !== "all" && (
        <label className={cn("inline-flex cursor-pointer select-none items-center gap-2 rounded-md border border-border px-2.5 text-xs", h, period.compare ? "text-foreground" : "text-muted-foreground")}>
          <input type="checkbox" className="h-3.5 w-3.5 accent-[hsl(var(--foreground))]" checked={period.compare} onChange={(e) => setCompare(e.target.checked)} />
          vs previous
        </label>
      )}
    </div>
  );
}

const TONE = { good: "text-success", bad: "text-destructive", neutral: "text-muted-foreground" } as const;

/** One line under a card's number: how it moved since the previous period, its colour saying whether that is good. */
export function DeltaLine({ change, period, before, inline = false, compact = false }: { change: Change; period: Period; before?: string; inline?: boolean; compact?: boolean }) {
  if (!period.compare) return null;
  const versus = period.previousLabel ? `vs ${period.previousLabel}` : "";
  const title = before !== undefined ? `Before: ${before}${period.previousLabel ? ` (${period.previousLabel})` : ""}` : versus || undefined;
  let body: ReactNode;
  switch (change.kind) {
    case "unknown":
      body = <span className="text-muted-foreground">{change.reason === "loading" ? "…" : "no earlier data"}</span>;
      break;
    case "few":
      body = <span className="text-muted-foreground">too few to compare</span>;
      break;
    case "same":
      body = <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-muted-foreground"><Minus className="h-3 w-3" />no change</span>;
      break;
    case "new":
      body = <span className={cn("inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-medium", TONE[change.tone])}><ArrowUpRight className="h-3 w-3" />new</span>;
      break;
    case "change": {
      const Arrow = change.up ? ArrowUpRight : ArrowDownRight;
      body = <span className={cn("inline-flex shrink-0 items-center gap-0.5 whitespace-nowrap font-medium tabular-nums", TONE[change.tone])}><Arrow className="h-3 w-3" />{change.text}</span>;
      break;
    }
  }
  return (
    <span title={title} className={cn("min-w-0 items-center gap-1.5 text-xs", inline ? "inline-flex" : "mt-1 flex")}>
      {body}
      {versus && !inline && !compact && change.kind !== "unknown" && change.kind !== "few" && <span className="truncate text-muted-foreground">{versus}</span>}
    </span>
  );
}
