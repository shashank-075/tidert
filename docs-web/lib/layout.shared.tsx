import type { BaseLayoutProps } from 'fumadocs-ui/layouts/shared';
import { gitConfig } from './shared';

export function baseOptions(): BaseLayoutProps {
  return {
    nav: {
      title: (
        <>
          <img src="/img/tide-mark-light.svg" alt="" className="size-6 dark:hidden" />
          <img src="/img/tide-mark-dark.svg" alt="" className="size-6 hidden dark:block" />
          <span className="font-semibold tracking-tight">TideRT</span>
          <span className="text-fd-muted-foreground font-normal">Docs</span>
        </>
      ),
      url: '/docs',
    },
    githubUrl: `https://github.com/${gitConfig.user}/${gitConfig.repo}`,
    links: [
      { text: 'Blog', url: '/blog' },
      { text: 'Discord', url: 'https://tidert.com/discord', external: true },
    ],
  };
}
