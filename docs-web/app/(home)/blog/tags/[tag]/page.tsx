import { notFound } from 'next/navigation';
import { getPosts, getTags } from '@/lib/blog';
import { BlogHeader, BlogShell, PostCard } from '@/components/blog';

export default async function Page(props: PageProps<'/blog/tags/[tag]'>) {
  const { tag } = await props.params;
  const posts = getPosts().filter((p) => p.tags.includes(tag));
  if (!posts.length) notFound();
  return (
    <BlogShell>
      <BlogHeader title={`${posts.length} post${posts.length > 1 ? 's' : ''} tagged “${tag}”`} />
      <div className="flex flex-col gap-5">
        {posts.map((p) => (
          <PostCard key={p.info.path} post={p} />
        ))}
      </div>
    </BlogShell>
  );
}

export function generateStaticParams() {
  return getTags().map(([tag]) => ({ tag }));
}

export async function generateMetadata(props: PageProps<'/blog/tags/[tag]'>) {
  const { tag } = await props.params;
  return { title: `Posts tagged “${tag}”` };
}
