import { llms, loader } from 'fumadocs-core/source';
import { docsRoute } from './shared';
import { defineDocs } from 'fumadocs-mdx/macro';
import { metaSchema, pageSchema } from 'fumadocs-core/source/schema';
import { z } from 'zod';
import { lucideIconsPlugin } from 'fumadocs-core/source/plugins/lucide-icons';

const docs = defineDocs({
  dir: 'content/docs',
  docs: {
    schema: pageSchema.extend({ sidebar_label: z.string().optional() }),
  },
  meta: {
    schema: metaSchema,
  },
});

export const source = loader(docs.toFumadocsSource(), {
  baseUrl: docsRoute,
  plugins: [
    lucideIconsPlugin(),
    {
      name: 'tidert:sidebar-label',
      transformPageTree: {
        file(node, filePath) {
          if (!filePath) return node;
          const file = this.storage.read(filePath);
          if (file?.format === 'page' && 'sidebar_label' in file.data && typeof file.data.sidebar_label === 'string') {
            node.name = file.data.sidebar_label;
          }
          return node;
        },
      },
    },
  ],
});

export const docsLlms = llms(source, {
  renderPage: async (page) => `# ${page.data.title} (${page.url})

${await page.data.getText('processed')}`,
  renderUrl: (item) => (/^\/.*\.(md|txt)$/.test(item.url) ? `/llms.mdx${item.url}` : item.url),
});
