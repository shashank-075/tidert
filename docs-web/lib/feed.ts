import { authors, blog, getPosts, slugOf } from '@/lib/blog';

const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function items() {
  return getPosts().map((p) => ({
    url: `${blog.site}/blog/${slugOf(p)}`,
    title: p.title ?? slugOf(p),
    description: p.description ?? '',
    date: new Date(`${p.date}T00:00:00Z`),
    authors: p.authors.map((a) => authors[a]?.name ?? a),
    tags: p.tags,
  }));
}

export function rss() {
  const list = items();
  return `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">
<channel>
<title>${esc(blog.title)}</title>
<link>${blog.site}/blog</link>
<description>${esc(blog.description)}</description>
<language>en</language>
<atom:link href="${blog.site}/blog/rss.xml" rel="self" type="application/rss+xml"/>
${list[0] ? `<lastBuildDate>${list[0].date.toUTCString()}</lastBuildDate>` : ''}
${list
  .map(
    (i) => `<item>
<title>${esc(i.title)}</title>
<link>${i.url}</link>
<guid>${i.url}</guid>
<pubDate>${i.date.toUTCString()}</pubDate>
<description>${esc(i.description)}</description>
${i.tags.map((t) => `<category>${esc(t)}</category>`).join('')}
</item>`,
  )
  .join('\n')}
</channel>
</rss>
`;
}

export function atom() {
  const list = items();
  return `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
<id>${blog.site}/blog</id>
<title>${esc(blog.title)}</title>
<subtitle>${esc(blog.description)}</subtitle>
<link href="${blog.site}/blog"/>
<link href="${blog.site}/blog/atom.xml" rel="self"/>
<updated>${(list[0]?.date ?? new Date(0)).toISOString()}</updated>
${list
  .map(
    (i) => `<entry>
<title>${esc(i.title)}</title>
<id>${i.url}</id>
<link href="${i.url}"/>
<updated>${i.date.toISOString()}</updated>
<summary>${esc(i.description)}</summary>
${i.authors.map((a) => `<author><name>${esc(a)}</name></author>`).join('')}
${i.tags.map((t) => `<category term="${esc(t)}"/>`).join('')}
</entry>`,
  )
  .join('\n')}
</feed>
`;
}
