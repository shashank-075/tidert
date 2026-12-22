import Link from 'next/link';
import { authors, formatDate, readingMinutes, slugOf, type Post } from '@/lib/blog';

export function TagList({ tags }: { tags: string[] }) {
  if (!tags.length) return null;
  return (
    <ul className="flex flex-wrap gap-1.5">
      {tags.map((t) => (
        <li key={t}>
          <Link
            href={`/blog/tags/${t}`}
            className="rounded-full border px-2.5 py-0.5 text-xs text-fd-muted-foreground transition-colors hover:border-fd-primary/40 hover:text-fd-foreground"
          >
            {t}
          </Link>
        </li>
      ))}
    </ul>
  );
}

export async function PostMeta({ post }: { post: Post }) {
  const minutes = await readingMinutes(post);
  const names = post.authors.map((a) => authors[a]?.name ?? a);
  return (
    <p className="text-sm text-fd-muted-foreground">
      <time dateTime={post.date}>{formatDate(post.date)}</time>
      {names.length > 0 && <> · {names.join(', ')}</>} · {minutes} min read
    </p>
  );
}

export function BlogHeader({ title, description }: { title: string; description?: string }) {
  return (
    <header className="mb-10 border-b pb-8">
      <h1 className="text-3xl font-semibold tracking-tight">{title}</h1>
      {description && <p className="mt-3 text-fd-muted-foreground">{description}</p>}
      <nav className="mt-5 flex gap-4 text-sm text-fd-muted-foreground">
        <Link href="/blog" className="hover:text-fd-foreground">All posts</Link>
        <Link href="/blog/tags" className="hover:text-fd-foreground">Tags</Link>
        <Link href="/blog/archive" className="hover:text-fd-foreground">Archive</Link>
        <Link href="/blog/authors" className="hover:text-fd-foreground">Authors</Link>
        <a href="/blog/rss.xml" className="hover:text-fd-foreground">RSS</a>
      </nav>
    </header>
  );
}

export async function PostCard({ post }: { post: Post }) {
  return (
    <article className="group relative rounded-xl border bg-fd-card p-6 transition-colors hover:border-fd-primary/40">
      <PostMeta post={post} />
      <h2 className="mt-2 text-xl font-semibold tracking-tight">
        <Link href={`/blog/${slugOf(post)}`} className="after:absolute after:inset-0">
          {post.title}
        </Link>
      </h2>
      {post.description && <p className="mt-2 text-fd-muted-foreground">{post.description}</p>}
      <div className="relative z-10 mt-4">
        <TagList tags={post.tags} />
      </div>
    </article>
  );
}

export function BlogShell({ children }: { children: React.ReactNode }) {
  return <main className="mx-auto w-full max-w-3xl px-6 py-14">{children}</main>;
}
