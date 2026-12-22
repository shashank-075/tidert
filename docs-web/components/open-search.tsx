'use client';
import { useEffect } from 'react';
import { useSearchContext } from 'fumadocs-ui/contexts/search';

export function OpenSearch() {
  const { setOpenSearch } = useSearchContext();
  useEffect(() => setOpenSearch(true), [setOpenSearch]);
  return (
    <button
      type="button"
      onClick={() => setOpenSearch(true)}
      className="rounded-lg border bg-fd-card px-4 py-2 text-sm text-fd-muted-foreground hover:text-fd-foreground"
    >
      Open search <kbd className="ml-2 font-mono text-xs">Ctrl K</kbd>
    </button>
  );
}
