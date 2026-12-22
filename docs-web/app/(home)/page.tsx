import type { Metadata } from 'next';
import Link from 'next/link';
import { ArrowRight, BookOpen, Code2, GraduationCap, Rocket, Server, Wrench } from 'lucide-react';
import { CopyCommand } from '@/components/copy-command';
import { formatDate, getPosts, slugOf } from '@/lib/blog';

export const metadata: Metadata = {
  title: { absolute: 'TideRT documentation' },
  description:
    'TideRT documentation: install the open-source agent backend, describe agents, plug them into your product, and run them in production.',
};

const sections = [
  { title: 'Quick start', body: 'Install the runtime, describe an agent and talk to it, in five minutes.', href: '/docs/language/getting-started', icon: Rocket },
  { title: 'Tutorial', body: 'From a first agent to a multi-agent app with tools, memory and approvals.', href: '/docs/tutorial', icon: GraduationCap },
  { title: 'Developer API', body: 'Conversations, streaming, approvals, users and plans, from your own server.', href: '/docs/api/api-index', icon: Code2 },
  { title: 'App language', body: 'The manifest: agents, models, tools, capabilities, context and memory.', href: '/docs/language', icon: BookOpen },
  { title: 'How-tos', body: 'Knowledge bases, MCP servers, agents that talk to each other, replays.', href: '/docs/howtos', icon: Wrench },
  { title: 'Deployment', body: 'Production settings, the gateway, traces, alerts and the dashboard.', href: '/docs/deployment', icon: Server },
];

export default function Page() {
  const latest = getPosts()[0];
  return (
    <main className="mx-auto w-full max-w-6xl px-6 pb-24">
      <section className="flex flex-col items-start gap-6 pt-20 pb-16 sm:pt-28">
        {latest && (
          <Link
            href={`/blog/${slugOf(latest)}`}
            className="group inline-flex items-center gap-2 rounded-full border bg-fd-card px-3 py-1 text-xs text-fd-muted-foreground transition-colors hover:text-fd-foreground"
          >
            <span className="font-medium text-fd-primary">Blog</span>
            <span className="max-w-[16rem] truncate sm:max-w-md">{latest.title}</span>
            <ArrowRight className="size-3 transition-transform group-hover:translate-x-0.5" />
          </Link>
        )}
        <h1 className="max-w-3xl text-4xl font-semibold tracking-tight sm:text-5xl">Build on TideRT</h1>
        <p className="max-w-2xl text-lg leading-relaxed text-fd-muted-foreground">
          Everything to run agents in production: install, describe them in a manifest, plug them into your product
          through the API, and operate them with the gateway.
        </p>
        <div className="flex flex-wrap gap-3">
          <Link
            href="/docs/install"
            className="inline-flex items-center gap-2 rounded-lg bg-fd-primary px-4 py-2 text-sm font-medium text-fd-primary-foreground transition-opacity hover:opacity-90"
          >
            Install TideRT <ArrowRight className="size-4" />
          </Link>
          <a
            href="https://tidert.com"
            className="inline-flex items-center rounded-lg border bg-fd-card px-4 py-2 text-sm font-medium transition-colors hover:bg-fd-accent"
          >
            What TideRT is
          </a>
        </div>
        <CopyCommand command="curl -fsSL https://get.tidert.dev | bash" />
      </section>

      <section aria-label="Documentation sections" className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
        {sections.map(({ title, body, href, icon: Icon }) => (
          <Link
            key={title}
            href={href}
            className="group flex flex-col gap-3 rounded-xl border bg-fd-card p-6 transition-colors hover:border-fd-primary/40 hover:bg-fd-accent/40"
          >
            <span className="flex size-9 items-center justify-center rounded-lg border bg-fd-background text-fd-primary">
              <Icon className="size-4.5" />
            </span>
            <span className="font-semibold">{title}</span>
            <span className="text-sm leading-relaxed text-fd-muted-foreground">{body}</span>
            <span className="mt-auto inline-flex items-center gap-1 pt-2 text-sm font-medium text-fd-primary">
              Read <ArrowRight className="size-3.5 transition-transform group-hover:translate-x-0.5" />
            </span>
          </Link>
        ))}
      </section>

      {latest && (
        <section className="mt-20 border-t pt-10">
          <div className="mb-6 flex items-baseline justify-between">
            <h2 className="text-lg font-semibold">From the blog</h2>
            <Link href="/blog" className="text-sm text-fd-muted-foreground hover:text-fd-foreground">
              All posts →
            </Link>
          </div>
          <Link href={`/blog/${slugOf(latest)}`} className="group block rounded-xl border bg-fd-card p-6 transition-colors hover:border-fd-primary/40">
            <p className="text-sm text-fd-muted-foreground">{formatDate(latest.date)}</p>
            <p className="mt-2 text-xl font-semibold tracking-tight">{latest.title}</p>
            {latest.description && <p className="mt-2 text-fd-muted-foreground">{latest.description}</p>}
          </Link>
        </section>
      )}
    </main>
  );
}
