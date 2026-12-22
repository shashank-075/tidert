import { authors, getPosts } from '@/lib/blog';
import { BlogHeader, BlogShell } from '@/components/blog';

export const metadata = { title: 'Authors' };

export default function Page() {
  const posts = getPosts();
  return (
    <BlogShell>
      <BlogHeader title="Authors" />
      <ul className="grid gap-4 sm:grid-cols-2">
        {Object.entries(authors).map(([id, a]) => {
          const n = posts.filter((p) => p.authors.includes(id)).length;
          return (
            <li key={id} className="rounded-xl border bg-fd-card p-5">
              <a href={a.url} className="font-medium hover:text-fd-primary">{a.name}</a>
              <p className="text-sm text-fd-muted-foreground">{a.title}</p>
              <p className="mt-3 text-sm text-fd-muted-foreground">{n} post{n > 1 ? 's' : ''}</p>
            </li>
          );
        })}
      </ul>
    </BlogShell>
  );
}
