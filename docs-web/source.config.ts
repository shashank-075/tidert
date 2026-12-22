import { defineConfig } from 'fumadocs-mdx/config';
import { remarkMdxMermaid } from 'fumadocs-core/mdx-plugins';

export default defineConfig({
  mdxOptions: {
    remarkPlugins: (plugins) => [remarkMdxMermaid, ...plugins],
    rehypeCodeOptions: {
      themes: { light: 'github-light', dark: 'github-dark-dimmed' },
      fallbackLanguage: 'text',
    },
  },
});
