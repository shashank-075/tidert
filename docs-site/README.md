# TideRT documentation site

The site is built with [Docusaurus](https://docusaurus.io/) from the pages in
`docs/`, and published on GitHub Pages by `.github/workflows/docs.yml` on every
push to `main`.

```bash
npm ci
npm start        # local preview with live reload
npm run build    # static site in build/
```

`DOCS_URL` sets the public address of the site (default
`https://tidert.github.io/tidert/`); links, the sitemap and `llms.txt` follow it.
