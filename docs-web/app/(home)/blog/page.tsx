import type { Metadata } from 'next';
import { blog, getPosts } from '@/lib/blog';
import { BlogHeader, BlogShell, PostCard } from '@/components/blog';

export const metadata: Metadata = {
  title: blog.title,
  description: blog.description,
  alternates: { types: { 'application/rss+xml': '/blog/rss.xml', 'application/atom+xml': '/blog/atom.xml' } },
};

export default function Page() {
  return (
    <BlogShell>
      <BlogHeader title={blog.title} description={blog.description} />
      <div className="flex flex-col gap-5">
        {getPosts().map((p) => (
          <PostCard key={p.info.path} post={p} />
        ))}
      </div>
    </BlogShell>
  );
}
