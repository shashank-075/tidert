import type { ReactNode } from "react";
import Link from "@docusaurus/Link";
import Layout from "@theme/Layout";
import Heading from "@theme/Heading";

import styles from "./index.module.css";

const SECTIONS: { title: string; body: string; to: string }[] = [
  { title: "Quick start", body: "Install the runtime, describe an agent and talk to it, in five minutes.", to: "/docs/language/getting-started" },
  { title: "Tutorial", body: "From a first agent to a multi-agent app with tools, memory and approvals.", to: "/docs/tutorial" },
  { title: "Developer API", body: "Conversations, streaming, approvals, users and plans, from your own server.", to: "/docs/api/api-index" },
  { title: "App language", body: "The manifest: agents, models, tools, capabilities, context and memory.", to: "/docs/language" },
  { title: "How-tos", body: "Knowledge bases, MCP servers, agents that talk to each other, replays.", to: "/docs/howtos" },
  { title: "Deployment", body: "Production settings, the gateway, traces, alerts and the dashboard.", to: "/docs/deployment" },
];

/** The docs' home: where to start, by what you want to do. */
export default function Home(): ReactNode {
  return (
    <Layout title="Documentation" description="TideRT documentation: install the open-source agent backend, describe agents, plug them into your product, and run them in production.">
      <main className={styles.page}>
        <header className={styles.hero}>
          <p className={styles.kicker}>Documentation</p>
          <Heading as="h1" className={styles.title}>
            Build on TideRT
          </Heading>
          <p className={styles.lead}>
            Everything to run agents in production: install, describe them in a manifest, plug them into your product
            through the API, and operate them with the gateway.
          </p>
          <div className={styles.actions}>
            <Link className={styles.primary} to="/docs/install">
              Install TideRT
            </Link>
            <Link className={styles.secondary} href="https://tidert.com">
              What TideRT is
            </Link>
          </div>
          <code className={styles.install}>
            <span className={styles.prompt}>$</span> curl -fsSL https://get.tidert.dev | bash
          </code>
        </header>

        <section className={styles.grid} aria-label="Documentation sections">
          {SECTIONS.map((s) => (
            <Link key={s.title} to={s.to} className={styles.card}>
              <span className={styles.cardTitle}>{s.title}</span>
              <span className={styles.cardBody}>{s.body}</span>
              <span className={styles.cardMore}>Read →</span>
            </Link>
          ))}
        </section>
      </main>
    </Layout>
  );
}
