import type { Metadata } from 'next';
import { OpenSearch } from '@/components/open-search';

export const metadata: Metadata = { title: 'Search', robots: { index: false } };

export default function Page() {
  return (
    <main className="mx-auto flex w-full max-w-xl flex-1 flex-col items-center justify-center gap-4 px-6 py-24 text-center">
      <h1 className="text-2xl font-semibold tracking-tight">Search the documentation</h1>
      <OpenSearch />
    </main>
  );
}
