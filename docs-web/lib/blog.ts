import { defineCollections } from 'fumadocs-mdx/macro';
import { pageSchema } from 'fumadocs-core/source/schema';
import { z } from 'zod';

const posts = defineCollections({
  type: 'doc',
  dir: 'content/blog',
  async: false,
  schema: pageSchema.extend({
    date: z.string(),
    authors: z.array(z.string()).default([]),
    tags: z.array(z.string()).default([]),
  }),
});

export const blog = {
  title: 'TideRT blog',
  description: 'Notes from building an open-source runtime for AI agents in production.',
  site: 'https://tidert.dev',
};

export const authors: Record<string, { name: string; title: string; url: string }> = {
  paul: { name: 'Paul Mbathe', title: 'TideRT maintainer', url: 'https://github.com/tidert/tidert' },
};

export type Post = (typeof posts.entries)[number];

export function slugOf(post: Post) {
  return post.info.path.replace(/\.mdx?$/, '');
}

export function getPosts(): Post[] {
  return [...posts.entries].sort((a, b) => b.date.localeCompare(a.date));
}

export function getPost(slug: string) {
  return getPosts().find((p) => slugOf(p) === slug);
}

export function getTags() {
  const count = new Map<string, number>();
  for (const p of getPosts()) for (const t of p.tags) count.set(t, (count.get(t) ?? 0) + 1);
  return [...count].sort((a, b) => a[0].localeCompare(b[0]));
}

export function formatDate(date: string) {
  return new Date(`${date}T00:00:00Z`).toLocaleDateString('en-US', {
    year: 'numeric',
    month: 'long',
    day: 'numeric',
    timeZone: 'UTC',
  });
}

export async function readingMinutes(post: Post) {
  const words = (await post.getText('raw')).split(/\s+/).filter(Boolean).length;
  return Math.max(1, Math.ceil(words / 200));
}
