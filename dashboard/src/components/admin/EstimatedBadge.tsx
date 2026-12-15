import { Badge } from "@/components/ui/badge";

/** Marks a call whose provider sent no usage: its tokens and cost are the gateway's estimate, never the provider's count. */
export function EstimatedBadge() {
  return (
    <Badge variant="outline" className="border-amber-500/60 font-mono text-[10px] text-amber-500" title="The provider sent no usage for this call: its tokens and cost are the gateway's estimate.">
      estimated
    </Badge>
  );
}
