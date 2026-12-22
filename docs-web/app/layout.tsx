import { Geist, Geist_Mono } from 'next/font/google';
import { Provider } from '@/components/provider';
import type { Metadata } from 'next';
import './global.css';

const description =
  'One Go runtime for agents in production: API and live events, durable sessions, end users, MCP tools, approvals, a model gateway with costs per customer, traces and replays.';

export const metadata: Metadata = {
  metadataBase: new URL('https://tidert.dev'),
  title: { default: 'TideRT - ship AI agents without building the backend', template: '%s | TideRT' },
  description,
  keywords: ['AI agents', 'agent runtime', 'LLM gateway', 'MCP', 'multi-agent', 'observability', 'evals', 'Go'],
  icons: { icon: '/img/favicon.png', apple: '/img/apple-touch-icon.png' },
  openGraph: { type: 'website', siteName: 'TideRT', images: '/img/og-default.png', description },
  twitter: { card: 'summary_large_image', images: '/img/og-default.png' },
};

const sans = Geist({ subsets: ['latin'], variable: '--font-geist' });
const mono = Geist_Mono({ subsets: ['latin'], variable: '--font-geist-mono' });

export default function Layout({ children }: LayoutProps<'/'>) {
  return (
    <html lang="en" className={`${sans.variable} ${mono.variable}`} suppressHydrationWarning>
      <body className="flex flex-col min-h-screen">
        <Provider>{children}</Provider>
      </body>
    </html>
  );
}
