import type { Metadata } from 'next';
import Link from 'next/link';
import { notFound } from 'next/navigation';
import { InlineTOC } from 'fumadocs-ui/components/inline-toc';
import { authors, blog, getPost, getPosts, slugOf } from '@/lib/blog';
import { getMDXComponents } from '@/components/mdx';
import { BlogShell, PostMeta, TagList } from '@/components/blog';

export default async function Page(props: PageProps<'/blog/[slug]'>) {
  const { slug } = await props.params;
  const post = getPost(slug);
  if (!post) notFound();
  const MDX = post.body;
  return (
    <BlogShell>
      <Link href="/blog" className="text-sm text-fd-muted-foreground hover:text-fd-foreground">
        ← {blog.title}
      </Link>
      <header className="mt-6 mb-8">
        <PostMeta post={post} />
        <h1 className="mt-3 text-3xl font-semibold leading-tight tracking-tight sm:text-4xl">{post.title}</h1>
        {post.description && <p className="mt-4 text-lg text-fd-muted-foreground">{post.description}</p>}
        <div className="mt-5 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-sm">
            {post.authors.map((a) => (
              <a key={a} href={authors[a]?.url} className="font-medium hover:text-fd-primary">
                {authors[a]?.name ?? a}
                <span className="font-normal text-fd-muted-foreground"> · {authors[a]?.title}</span>
              </a>
            ))}
          </div>
          <TagList tags={post.tags} />
        </div>
      </header>
      {post.toc.length > 2 && <InlineTOC items={post.toc} className="mb-8" />}
      <article className="prose min-w-0">
        <MDX components={getMDXComponents()} />
      </article>
    </BlogShell>
  );
}

export function generateStaticParams() {
  return getPosts().map((p) => ({ slug: slugOf(p) }));
}

export async function generateMetadata(props: PageProps<'/blog/[slug]'>): Promise<Metadata> {
  const { slug } = await props.params;
  const post = getPost(slug);
  if (!post) notFound();
  return {
    title: post.title,
    description: post.description,
    openGraph: { type: 'article', title: post.title, description: post.description, publishedTime: post.date, tags: post.tags },
  };
}
