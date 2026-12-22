import Link from 'next/link';
import { getTags } from '@/lib/blog';
import { BlogHeader, BlogShell } from '@/components/blog';

export const metadata = { title: 'Tags' };

export default function Page() {
  return (
    <BlogShell>
      <BlogHeader title="Tags" />
      <ul className="flex flex-wrap gap-2">
        {getTags().map(([t, n]) => (
          <li key={t}>
            <Link href={`/blog/tags/${t}`} className="inline-flex items-center gap-2 rounded-full border px-3.5 py-1.5 text-sm hover:border-fd-primary/40">
              {t}
              <span className="text-fd-muted-foreground">{n}</span>
            </Link>
          </li>
        ))}
      </ul>
    </BlogShell>
  );
}
