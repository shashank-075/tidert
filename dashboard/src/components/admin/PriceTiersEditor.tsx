import { Plus, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { PriceTier } from "@/lib/api/config";

const PRICES: { key: keyof PriceTier; label: string }[] = [
  { key: "cost_per_1k_input_tokens", label: "input" },
  { key: "cost_per_1k_output_tokens", label: "output" },
  { key: "cost_per_1k_cache_read_tokens", label: "cache read" },
  { key: "cost_per_1k_cache_write_tokens", label: "cache write" },
];

export function PriceTiersEditor({ value, onChange }: { value: PriceTier[]; onChange: (t: PriceTier[]) => void }) {
  const update = (i: number, patch: Partial<PriceTier>) => onChange(value.map((t, j) => (j === i ? { ...t, ...patch } : t)));
  return (
    <div className="grid gap-2 rounded-md border border-border/40 p-3">
      <div className="flex items-center justify-between">
        <Label className="text-xs">
          Long-prompt prices
          <span className="ml-1 text-muted-foreground">
            (a request whose input passes the size is billed whole at these $/1k; 0 keeps the model's price)
          </span>
        </Label>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="h-7"
          disabled={value.length >= 8}
          onClick={() => onChange([...value, { above_input_tokens: 200000 }])}
        >
          <Plus className="mr-1 h-3.5 w-3.5" /> Tier
        </Button>
      </div>
      {value.map((t, i) => (
        <div key={i} className="grid grid-cols-[1.2fr_repeat(4,1fr)_auto] items-end gap-2">
          <div>
            <Label className="text-xs text-muted-foreground">above input tokens</Label>
            <Input
              type="number"
              min={1}
              value={t.above_input_tokens}
              onChange={(e) => update(i, { above_input_tokens: Number(e.target.value || 0) })}
              className="h-8 font-mono text-xs"
            />
          </div>
          {PRICES.map((p) => (
            <div key={p.key}>
              <Label className="text-xs text-muted-foreground">{p.label}</Label>
              <Input
                type="number"
                step="0.00001"
                min={0}
                value={(t[p.key] as number | undefined) ?? 0}
                onChange={(e) => update(i, { [p.key]: Number(e.target.value || 0) })}
                className="h-8 font-mono text-xs"
              />
            </div>
          ))}
          <Button type="button" size="icon" variant="ghost" className="h-[34px] w-[34px]" aria-label="remove tier" onClick={() => onChange(value.filter((_, j) => j !== i))}>
            <X className="h-4 w-4" />
          </Button>
        </div>
      ))}
    </div>
  );
}
