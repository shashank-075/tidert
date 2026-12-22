'use client';
import { useState } from 'react';
import { Check, Copy } from 'lucide-react';

export function CopyCommand({ command }: { command: string }) {
  const [done, setDone] = useState(false);
  return (
    <div className="flex w-full max-w-xl items-center gap-3 rounded-xl border bg-fd-card py-2.5 pl-4 pr-2 font-mono text-sm shadow-sm">
      <span className="select-none text-fd-muted-foreground">$</span>
      <code className="flex-1 overflow-x-auto whitespace-nowrap">{command}</code>
      <button
        type="button"
        aria-label="Copy command"
        onClick={() => {
          void navigator.clipboard.writeText(command);
          setDone(true);
          setTimeout(() => setDone(false), 1500);
        }}
        className="rounded-md p-1.5 text-fd-muted-foreground transition-colors hover:bg-fd-accent hover:text-fd-foreground"
      >
        {done ? <Check className="size-4" /> : <Copy className="size-4" />}
      </button>
    </div>
  );
}
