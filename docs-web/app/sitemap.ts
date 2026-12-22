import type { MetadataRoute } from 'next';
import { source } from '@/lib/source';
import { blog, getPosts, getTags, slugOf } from '@/lib/blog';

export const dynamic = 'force-static';

export default function sitemap(): MetadataRoute.Sitemap {
  const paths = [
    '/',
    ...source.getPages().map((p) => p.url),
    '/blog',
    '/blog/archive',
    '/blog/authors',
    '/blog/tags',
    ...getTags().map(([t]) => `/blog/tags/${t}`),
    ...getPosts().map((p) => `/blog/${slugOf(p)}`),
  ];
  return paths.map((p) => ({ url: `${blog.site}${p}`, changeFrequency: 'weekly', priority: 0.5 }));
}
