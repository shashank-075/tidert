# tidert.dev

The documentation site, home page and blog, built with
[Fumadocs](https://fumadocs.dev) on Next.js as a static export.

- `content/docs/` is generated from `docs-site/docs/` by `npm run content`;
  `content/docs/(runtime)/index.mdx` and the `meta.json` files (sidebar order)
  are written by hand.
- `content/blog/` holds the blog posts.
- `public/llms.txt` and `public/llms-full.txt` come from `npm run llms`.

```bash
npm ci
npm run build    # static site in out/
```
