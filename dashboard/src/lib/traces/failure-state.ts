import type { FailureCause } from "@/lib/api/traces";

/** Where a cause sits in the Failures view: open, resolved or archived. */
export type FailureState = "open" | "resolved" | "archived";

/** Open holds the causes nobody handled and the resolved ones that failed again. */
export function stateOf(c: Pick<FailureCause, "status">): FailureState {
  return c.status === "resolved" ? "resolved" : c.status === "archived" ? "archived" : "open";
}
