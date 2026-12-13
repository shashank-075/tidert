import { useMemo, useState } from "react";

export type SortDir = "asc" | "desc";
export type Sort<K extends string> = { key: K; dir: SortDir };

/** A table's sort: a click on the active column flips its direction, a click on another sorts by it, largest first. */
export function useSort<K extends string>(initial: Sort<K>): [Sort<K>, (key: K) => void] {
  const [sort, setSort] = useState(initial);
  const toggle = (key: K) => setSort((s) => (s.key === key ? { key, dir: s.dir === "desc" ? "asc" : "desc" } : { key, dir: "desc" }));
  return [sort, toggle];
}

export function useSorted<T, K extends string>(rows: T[], sort: Sort<K>, value: (row: T, key: K) => number | string | null | undefined): T[] {
  return useMemo(() => {
    const out = [...rows];
    out.sort((a, b) => {
      const x = value(a, sort.key);
      const y = value(b, sort.key);
      if (x == null && y == null) return 0;
      if (x == null) return 1;
      if (y == null) return -1;
      const c = typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y));
      return sort.dir === "asc" ? c : -c;
    });
    return out;
  }, [rows, sort, value]);
}
