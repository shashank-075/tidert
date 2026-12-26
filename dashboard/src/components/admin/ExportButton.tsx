/**
 * Pure-frontend table export.
 *
 * Zero gateway impact: serialises the rows already in memory into a
 * Blob and triggers a download via URL.createObjectURL.
 *
 * Usage:
 *   <ExportButton
 *     rows={filteredModels}
 *     columns={[
 *       { key: "alias", label: "alias" },
 *       { key: "provider_slug", label: "provider" },
 *       { key: "cost_per_1k_input_tokens", label: "input_per_1k", format: (n) => n.toFixed(6) },
 *     ]}
 *     filename="models"
 *   />
 */
import { useState } from "react";
import { Download, FileJson, FileSpreadsheet } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

export type ExportColumn<T> = {
  key: keyof T | string;
  label: string;
  format?: (value: unknown, row: T) => string | number | null | undefined;
};

type Format = "csv" | "json";

function pick<T>(row: T, key: string): unknown {
  if (key.includes(".")) {
    return key
      .split(".")
      .reduce<unknown>(
        (acc, part) =>
          acc && typeof acc === "object"
            ? (acc as Record<string, unknown>)[part]
            : undefined,
        row,
      );
  }
  return (row as Record<string, unknown>)[key];
}

function escapeCsv(value: unknown): string {
  if (value === null || value === undefined) return "";
  const s = typeof value === "string" ? value : JSON.stringify(value);
  // Quote when the value contains a comma, quote, newline or starts with whitespace.
  // Escape inner quotes by doubling them (RFC 4180).
  if (/[",\n\r]/.test(s) || /^\s|\s$/.test(s)) {
    return `"${s.replace(/"/g, '""')}"`;
  }
  return s;
}

function toCsv<T>(rows: T[], columns: ExportColumn<T>[]): string {
  const head = columns.map((c) => escapeCsv(c.label)).join(",");
  const body = rows
    .map((row) =>
      columns
        .map((c) => {
          const raw = pick(row, String(c.key));
          const value = c.format ? c.format(raw, row) : raw;
          return escapeCsv(value);
        })
        .join(","),
    )
    .join("\n");
  return `${head}\n${body}`;
}

function toJson<T>(rows: T[], columns: ExportColumn<T>[] | null): string {
  if (!columns) return JSON.stringify(rows, null, 2);
  // Project to a stable, narrower shape so the JSON export matches what the
  // user sees in the table — without internal fields that may be sensitive.
  const projected = rows.map((row) => {
    const out: Record<string, unknown> = {};
    for (const c of columns) {
      const raw = pick(row, String(c.key));
      out[c.label] = c.format ? c.format(raw, row) : raw;
    }
    return out;
  });
  return JSON.stringify(projected, null, 2);
}

function triggerDownload(content: string, filename: string, mime: string) {
  const blob = new Blob([content], { type: `${mime};charset=utf-8;` });
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = filename;
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  // Release the blob URL on the next microtask so older browsers finish the
  // download dialog before we revoke it.
  setTimeout(() => URL.revokeObjectURL(url), 0);
}

function isoStamp(): string {
  const d = new Date();
  const pad = (n: number) => String(n).padStart(2, "0");
  return (
    `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}` +
    `-${pad(d.getHours())}${pad(d.getMinutes())}`
  );
}

export function ExportButton<T>({
  rows,
  columns,
  filename,
  disabled,
  size = "sm",
  variant = "outline",
}: {
  rows: T[];
  columns: ExportColumn<T>[];
  filename: string;
  disabled?: boolean;
  size?: "sm" | "default" | "icon";
  variant?: "outline" | "ghost" | "secondary";
}) {
  const [open, setOpen] = useState(false);
  const empty = !rows || rows.length === 0;

  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger asChild>
        <Button
          size={size}
          variant={variant}
          disabled={!!disabled || empty}
          className="gap-1.5"
          title={empty ? "Nothing to export" : `Export ${rows.length} rows`}
        >
          <Download className="h-3.5 w-3.5" />
          Export
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-44">
        <DropdownMenuLabel className="text-xs font-medium text-muted-foreground">
          {rows.length} row{rows.length === 1 ? "" : "s"}
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        <DropdownMenuItem
          onClick={() => {
            triggerDownload(
              toCsv(rows, columns),
              `${filename}-${isoStamp()}.csv`,
              "text/csv",
            );
            setOpen(false);
          }}
        >
          <FileSpreadsheet className="mr-2 h-4 w-4" />
          <span>CSV</span>
        </DropdownMenuItem>
        <DropdownMenuItem
          onClick={() => {
            triggerDownload(
              toJson(rows, columns),
              `${filename}-${isoStamp()}.json`,
              "application/json",
            );
            setOpen(false);
          }}
        >
          <FileJson className="mr-2 h-4 w-4" />
          <span>JSON</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export { toCsv as exportToCsvString, toJson as exportToJsonString };
