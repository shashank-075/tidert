/**
 * Provider compare matrix.
 *
 * Pick a SOURCE alias + N CANDIDATE aliases + a window. The gateway
 * aggregates the source's historical traffic over the window and
 * re-costs the same volume against each candidate's pricing. Tells
 * you which provider would have been cheaper without re-running any
 * traffic.
 *
 * Backed by GET /admin/usage/compare-aliases — one cold SQL query
 * per page submit, no impact on the dispatch hot path.
 */
import { useMemo, useState } from "react";
import { ArrowLeftRight, Check, X } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { ExportButton } from "@/components/admin/ExportButton";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { Checkbox } from "@/components/ui/checkbox";
import { useModels } from "@/lib/api/config";
import { useUsageCompareAliases } from "@/lib/api/usage";
import { Paged } from "@/components/admin/Paged";

const MAX_CANDIDATES = 12;

export default function Compare() {
  const models = useModels();
  const allAliases = useMemo(
    () => (models.data?.rows ?? []).map((m) => m.alias).sort(),
    [models.data],
  );

  const [source, setSource] = useState<string>("");
  const [candidates, setCandidates] = useState<string[]>([]);
  const [days, setDays] = useState<number>(30);
  const [submitted, setSubmitted] = useState<{
    source: string;
    candidates: string[];
    days: number;
  } | null>(null);

  const toggleCandidate = (alias: string) => {
    setCandidates((prev) => {
      if (prev.includes(alias)) return prev.filter((a) => a !== alias);
      if (prev.length >= MAX_CANDIDATES) return prev;
      return [...prev, alias];
    });
  };

  const q = useUsageCompareAliases({
    source: submitted?.source ?? "",
    candidates: submitted?.candidates ?? [],
    days: submitted?.days ?? days,
    enabled: !!submitted,
  });

  const onRun = () => {
    if (!source || candidates.length === 0) return;
    setSubmitted({ source, candidates, days });
  };

  return (
    <PageContainer>
      <SectionHeader
        title="Compare providers"
        description="Re-price past traffic on other models."
        action={
          q.data && (
            <ExportButton
              rows={q.data.candidates}
              filename={`compare-${q.data.source}-${q.data.days}d`}
              columns={[
                { key: "alias", label: "alias" },
                { key: "provider", label: "provider" },
                { key: "cost_usd", label: "hypothetical_cost_usd" },
                { key: "delta_usd", label: "delta_vs_actual" },
                { key: "delta_pct", label: "delta_pct" },
                { key: "chat_cost_usd", label: "chat_cost_usd" },
                { key: "audio_cost_usd", label: "audio_cost_usd" },
                { key: "found", label: "alias_found" },
              ]}
            />
          )
        }
      />

      <div className="surface mt-4 grid gap-4 rounded-lg p-4 lg:grid-cols-[1fr_2fr]">
        <div>
          <label className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            Source alias
          </label>
          <Select value={source} onValueChange={setSource}>
            <SelectTrigger className="mt-1 font-mono text-xs">
              <SelectValue placeholder="pick the alias to re-cost…" />
            </SelectTrigger>
            <SelectContent>
              {allAliases.map((a) => (
                <SelectItem key={a} value={a} className="font-mono text-xs">
                  {a}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <label className="mt-4 block font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            Window
          </label>
          <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
            <SelectTrigger className="mt-1 font-mono text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="7">last 7 days</SelectItem>
              <SelectItem value="14">last 14 days</SelectItem>
              <SelectItem value="30">last 30 days</SelectItem>
              <SelectItem value="90">last 90 days</SelectItem>
              <SelectItem value="180">last 180 days</SelectItem>
            </SelectContent>
          </Select>

          <Button
            className="mt-4 w-full"
            onClick={onRun}
            disabled={!source || candidates.length === 0 || q.isFetching}
          >
            {q.isFetching ? "Computing…" : (
              <>
                <ArrowLeftRight className="mr-1 h-4 w-4" />
                Run comparison
              </>
            )}
          </Button>

          {candidates.length === 0 && (
            <p className="mt-2 text-[10px] text-muted-foreground">
              Pick at least one candidate on the right ({MAX_CANDIDATES} max).
            </p>
          )}
        </div>

        <div>
          <label className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            Candidates ({candidates.length}/{MAX_CANDIDATES})
          </label>
          <div className="mt-1 grid max-h-72 grid-cols-2 gap-1 overflow-y-auto rounded border border-border p-2">
            {allAliases
              .filter((a) => a !== source)
              .map((a) => (
                <label
                  key={a}
                  className="flex cursor-pointer items-center gap-2 rounded px-2 py-1 font-mono text-xs hover:bg-secondary/40"
                >
                  <Checkbox
                    checked={candidates.includes(a)}
                    onCheckedChange={() => toggleCandidate(a)}
                    disabled={
                      !candidates.includes(a)
                      && candidates.length >= MAX_CANDIDATES
                    }
                  />
                  <span className="truncate">{a}</span>
                </label>
              ))}
            {allAliases.length === 0 && (
              <div className="col-span-2 p-3 text-center text-xs text-muted-foreground">
                No models in catalogue.
              </div>
            )}
          </div>
        </div>
      </div>

      {q.error && (
        <div className="surface mt-4 rounded-lg p-4 text-sm text-destructive">
          {(q.error as Error).message}
        </div>
      )}

      {q.data && <CompareResults data={q.data} />}
    </PageContainer>
  );
}

function CompareResults({
  data,
}: {
  data: NonNullable<ReturnType<typeof useUsageCompareAliases>["data"]>;
}) {
  const sorted = [...data.candidates].sort((a, b) => {
    const av = a.cost_usd ?? Infinity;
    const bv = b.cost_usd ?? Infinity;
    return av - bv;
  });
  const cheapest = sorted.find((c) => c.found && c.cost_usd !== null);

  return (
    <div className="mt-6 space-y-4">
      {/* Volume + actual cost summary */}
      <div className="surface grid grid-cols-2 gap-4 rounded-lg p-4 md:grid-cols-4">
        <Stat label="actual cost" value={`$${fmtUsd(data.actual_cost_usd)}`} accent="primary" />
        <Stat label="requests" value={data.volume.requests.toLocaleString()} />
        <Stat
          label="tokens"
          value={(
            data.volume.prompt_tokens + data.volume.completion_tokens
          ).toLocaleString()}
          hint={`${data.volume.cache_read_tokens.toLocaleString()} cached read`}
        />
        <Stat
          label="audio"
          value={`${data.volume.audio_minutes.toFixed(2)}m`}
          hint={`${data.volume.transcriptions} transcription${data.volume.transcriptions === 1 ? "" : "s"}`}
        />
      </div>

      {/* The matrix */}
      <div className="surface overflow-hidden rounded-lg">
        <Paged rows={sorted}>{(pageRows) => (
        <table className="w-full font-mono text-sm">
          <thead className="bg-secondary/40 text-left text-xs uppercase tracking-wider text-muted-foreground">
            <tr>
              <th className="px-4 py-2">candidate alias</th>
              <th className="px-4 py-2">provider</th>
              <th className="px-4 py-2 text-right">cost (usd)</th>
              <th className="px-4 py-2 text-right">Δ vs actual</th>
              <th className="px-4 py-2 text-right">Δ %</th>
              <th className="px-4 py-2"></th>
            </tr>
          </thead>
          <tbody className="divide-y divide-border">
            {pageRows.map((c) => {
              const isCheapest = cheapest && c.alias === cheapest.alias;
              const cheaper = (c.delta_usd ?? 0) < 0;
              return (
                <tr
                  key={c.alias}
                  className={`${isCheapest ? "bg-success/5" : ""} hover:bg-secondary/30`}
                >
                  <td className="px-4 py-2.5">
                    <div className="flex items-center gap-2">
                      <span className="truncate">{c.alias}</span>
                      {isCheapest && (
                        <Badge variant="default" className="font-mono text-[9px]">
                          best
                        </Badge>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-2.5 text-xs text-muted-foreground">
                    {c.provider ?? "—"}
                  </td>
                  <td className="px-4 py-2.5 text-right tabular-nums">
                    {!c.found ? (
                      <span className="text-muted-foreground" title="alias not found in catalogue">
                        —
                      </span>
                    ) : (
                      `$${fmtUsd(c.cost_usd ?? 0)}`
                    )}
                  </td>
                  <td
                    className={`px-4 py-2.5 text-right tabular-nums ${
                      !c.found ? "text-muted-foreground" : cheaper ? "text-success" : "text-warning"
                    }`}
                  >
                    {!c.found || c.delta_usd === null
                      ? "—"
                      : `${cheaper ? "" : "+"}$${fmtUsd(c.delta_usd)}`}
                  </td>
                  <td
                    className={`px-4 py-2.5 text-right tabular-nums ${
                      !c.found ? "text-muted-foreground" : cheaper ? "text-success" : "text-warning"
                    }`}
                  >
                    {c.delta_pct === null ? (
                      "—"
                    ) : (
                      <>
                        {cheaper ? "▼ " : "▲ "}
                        {Math.abs(c.delta_pct).toFixed(1)}%
                      </>
                    )}
                  </td>
                  <td className="px-4 py-2.5 text-center">
                    {c.found ? (
                      <Check className="inline h-3.5 w-3.5 text-muted-foreground" />
                    ) : (
                      <X
                        className="inline h-3.5 w-3.5 text-destructive"
                        // alias missing from gateway_models — usually a typo
                      />
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        )}</Paged>
      </div>

      <p className="text-xs text-muted-foreground">
        Re-costed using each candidate's 4-tier prices (input, cache-read,
        cache-write, output) plus per-minute audio. Same volume mix as the
        source — no traffic was actually re-routed.
      </p>
    </div>
  );
}

function Stat({
  label,
  value,
  hint,
  accent,
}: {
  label: string;
  value: string;
  hint?: string;
  accent?: "primary";
}) {
  return (
    <div>
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div
        className={`mt-1 font-mono text-lg font-semibold tabular-nums ${
          accent === "primary" ? "text-primary" : ""
        }`}
      >
        {value}
      </div>
      {hint && (
        <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">
          {hint}
        </div>
      )}
    </div>
  );
}

function fmtUsd(n: number): string {
  if (Math.abs(n) >= 100) return n.toFixed(2);
  if (Math.abs(n) >= 1) return n.toFixed(4);
  return n.toFixed(6);
}
