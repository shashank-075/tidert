import Link from 'next/link';
import { formatDate, getPosts, slugOf } from '@/lib/blog';
import { BlogHeader, BlogShell } from '@/components/blog';

export const metadata = { title: 'Archive' };

export default function Page() {
  const years = new Map<string, ReturnType<typeof getPosts>>();
  for (const p of getPosts()) years.set(p.date.slice(0, 4), [...(years.get(p.date.slice(0, 4)) ?? []), p]);
  return (
    <BlogShell>
      <BlogHeader title="Archive" />
      {[...years].map(([year, posts]) => (
        <section key={year} className="mb-10">
          <h2 className="mb-4 text-lg font-semibold">{year}</h2>
          <ul className="flex flex-col divide-y border-y">
            {posts.map((p) => (
              <li key={p.info.path} className="flex flex-col gap-1 py-3 sm:flex-row sm:items-baseline sm:gap-6">
                <time dateTime={p.date} className="w-36 shrink-0 text-sm text-fd-muted-foreground">
                  {formatDate(p.date)}
                </time>
                <Link href={`/blog/${slugOf(p)}`} className="font-medium hover:text-fd-primary">
                  {p.title}
                </Link>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </BlogShell>
  );
}
