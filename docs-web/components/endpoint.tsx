import { cn } from '@/lib/cn';

const tone: Record<string, string> = {
  GET: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
  POST: 'bg-sky-500/10 text-sky-700 dark:text-sky-300',
  PUT: 'bg-amber-500/10 text-amber-700 dark:text-amber-300',
  PATCH: 'bg-violet-500/10 text-violet-700 dark:text-violet-300',
  DELETE: 'bg-rose-500/10 text-rose-700 dark:text-rose-300',
};

export function Endpoint({ method, path }: { method: string; path: string }) {
  const parts = path.split(/(\{[^}]+\})/g).filter(Boolean);
  return (
    <div className="not-prose my-4 flex items-center gap-3 overflow-x-auto rounded-xl bg-fd-muted px-4 py-3 font-mono text-sm">
      <span className={cn('shrink-0 rounded-md px-2 py-0.5 text-xs font-semibold tracking-wide', tone[method] ?? 'bg-fd-accent')}>{method}</span>
      <code className="whitespace-nowrap">
        {parts.map((p, i) =>
          p.startsWith('{') ? (
            <span key={i} className="text-fd-primary">
              {p}
            </span>
          ) : (
            <span key={i}>{p}</span>
          ),
        )}
      </code>
    </div>
  );
}
