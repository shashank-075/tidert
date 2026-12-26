import { Badge } from "@/components/ui/badge";

/** Marks a call whose provider sent no usage and whose model has no public tokenizer: it is billed, but its tokens are not measured. */
export function EstimatedBadge() {
  return (
    <Badge variant="outline" className="border-warning/60 text-xs text-warning" title="The provider sent no usage for this call and its model's maker publishes no tokenizer: its tokens are not measured.">
      not measured
    </Badge>
  );
}

/** Marks a call whose provider sent no usage: the gateway counted what was sent and generated with the model's own tokenizer. */
export function CountedBadge() {
  return (
    <Badge variant="outline" className="text-xs text-muted-foreground" title="The provider sent no usage for this call: the gateway counted what was sent and generated with the model's own tokenizer, without the provider's own framing.">
      counted by the gateway
    </Badge>
  );
}
