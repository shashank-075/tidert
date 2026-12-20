import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { ModelInput } from "@/lib/api/config";

/** A model's own margin, in percent on top of its cost. */
export function MarginField({ form, onChange }: { form: ModelInput; onChange: (patch: Partial<ModelInput>) => void }) {
  return (
    <div>
      <Label className="text-xs">
        Margin %
        <span className="ml-1 text-muted-foreground">(empty = gateway default)</span>
      </Label>
      <Input
        type="number"
        step="0.1"
        min={-100}
        max={1000}
        value={form.markup_percent ?? ""}
        onChange={(e) => onChange({ markup_percent: e.target.value === "" ? null : Number(e.target.value) })}
        className="font-mono"
        placeholder="default"
      />
    </div>
  );
}
