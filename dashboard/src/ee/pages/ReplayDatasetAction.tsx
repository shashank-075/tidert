import { useState } from "react";
import { Play } from "lucide-react";
import { Button } from "@/components/ui/button";
import { StartReplayDialog } from "./Replays";

/** The Replay button of a dataset, with the dialog that starts a replay. */
export function ReplayDatasetAction({ dataset, name, disabled }: { dataset: number; name: string; disabled: boolean }) {
  const [replaying, setReplaying] = useState(false);
  return (
    <>
      <Button size="sm" disabled={disabled} onClick={() => setReplaying(true)}><Play className="mr-1 h-4 w-4" /> Replay</Button>
      {replaying && <StartReplayDialog dataset={dataset} name={name} open={replaying} onClose={() => setReplaying(false)} />}
    </>
  );
}
