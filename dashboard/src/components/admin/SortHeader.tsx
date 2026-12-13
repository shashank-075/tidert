import { ArrowDown, ArrowUp, ArrowUpDown } from "lucide-react";
import type { Sort } from "@/lib/sort";
import { cn } from "@/lib/utils";

/** A column header that sorts its table: the arrow shows the active column and its direction. */
export function SortHeader<K extends string>({ label, sortKey, sort, onSort, align = "left", className }: { label: string; sortKey: K; sort: Sort<K>; onSort: (key: K) => void; align?: "left" | "right"; className?: string }) {
  const active = sort.key === sortKey;
  const Icon = !active ? ArrowUpDown : sort.dir === "desc" ? ArrowDown : ArrowUp;
  return (
    <th aria-sort={active ? (sort.dir === "desc" ? "descending" : "ascending") : "none"} className={cn("px-3 py-2 font-normal", align === "right" && "text-right", className)}>
      <button type="button" onClick={() => onSort(sortKey)} className={cn("inline-flex items-center gap-1 hover:text-foreground", active && "text-foreground", align === "right" && "flex-row-reverse")}>
        {label}
        <Icon className={cn("h-3 w-3", !active && "opacity-40")} aria-hidden />
      </button>
    </th>
  );
}
