// @ts-check
const { themes: prismThemes } = require("prism-react-renderer");

const site = new URL(process.env.DOCS_URL || "https://tidert.dev/");

/** @type {import('@docusaurus/types').Config} */
const config = {
  title: "TideRT",
  tagline: "Ship AI agents in your product without building the backend. Open source, self-hosted.",
  favicon: "img/favicon.ico",

  url: site.origin,
  baseUrl: site.pathname.endsWith("/") ? site.pathname : `${site.pathname}/`,
  trailingSlash: false,

  organizationName: "tidert",
  projectName: "tidert",

  // Fail the build on missing pages (keeps deploy from shipping a blank/broken nav).
  onBrokenLinks: "throw",
  onBrokenAnchors: "warn",

  i18n: {
    defaultLocale: "en",
    locales: ["en"],
  },

  markdown: {
    mermaid: true,
    hooks: {
      onBrokenMarkdownLinks: "warn",
    },
  },

  themes: [
    "@docusaurus/theme-mermaid",
    [
      require.resolve("@easyops-cn/docusaurus-search-local"),
      /** @type {import('@easyops-cn/docusaurus-search-local').PluginOptions} */
      ({
        hashed: true,
        indexBlog: false,
        indexPages: true,
        docsRouteBasePath: "/docs",
        highlightSearchTermsOnTargetPage: true,
        searchResultLimits: 8,
        searchBarShortcut: false,
        searchBarShortcutHint: false,
      }),
    ],
  ],

  presets: [
    [
      "classic",
      /** @type {import('@docusaurus/preset-classic').Options} */
      ({
        docs: {
          path: "docs",
          routeBasePath: "/docs",
          sidebarPath: "./sidebars.js",
          // No "Edit this page" — these docs are for app authors, not a
          // contributor workflow into the docs repo.
          // archive/ = daemon API & internal notes, not user YAML docs
          exclude: [
            "_internal/**",
            "archive/**",
            "**/_drafts/**",
            "reference/api/**",
          ],
        },
        blog: {
          routeBasePath: "/blog",
          blogTitle: "TideRT blog",
          blogDescription: "Notes from building an open-source runtime for AI agents in production.",
          showReadingTime: true,
          postsPerPage: 10,
          onInlineAuthors: "ignore",
        },
        theme: {
          customCss: "./src/css/custom.css",
        },
        sitemap: {
          lastmod: "date",
          changefreq: "weekly",
          priority: 0.5,
          filename: "sitemap.xml",
        },
      }),
    ],
  ],

  themeConfig:
    /** @type {import('@docusaurus/preset-classic').ThemeConfig} */
    ({
      image: "img/og-default.png",

      metadata: [
        {
          name: "description",
          content:
            "One Go runtime for agents in production: API and live events, durable sessions, end users, MCP tools, approvals, a model gateway with costs per customer, traces and replays.",
        },
        { name: "keywords", content: "AI agents, agent runtime, LLM gateway, MCP, multi-agent, observability, evals, Go, OpenAI, Anthropic" },
        { name: "theme-color", content: "#0D9488" },
        { name: "robots", content: "index, follow" },
        { name: "twitter:card", content: "summary_large_image" },
        { name: "twitter:title", content: "TideRT - ship AI agents without building the backend" },
        { name: "twitter:description", content: "One Go runtime for agents in production: API and live events, durable sessions, end users, MCP tools, approvals, a model gateway with costs per customer, traces and replays." },
        { property: "og:type", content: "website" },
        { property: "og:site_name", content: "TideRT" },
        { property: "og:title", content: "TideRT - ship AI agents without building the backend" },
        { property: "og:description", content: "One Go runtime for agents in production: API and live events, durable sessions, end users, MCP tools, approvals, a model gateway with costs per customer, traces and replays." },
      ],

      navbar: {
        title: "TideRT",
        logo: {
          alt: "TideRT",
          src: "img/tide-mark-light.svg",
          srcDark: "img/tide-mark-dark.svg",
          width: 28,
          height: 28,
          className: "brand-logo",
        },
        hideOnScroll: false,
        items: [
          {
            type: "docSidebar",
            sidebarId: "guideSidebar",
            position: "left",
            label: "Language",
          },
          {
            type: "docSidebar",
            sidebarId: "modulesSidebar",
            position: "left",
            label: "Reference",
          },
          {
            to: "/docs/tutorial/",
            position: "left",
            label: "Tutorial",
          },
          {
            to: "/docs/concepts/",
            position: "left",
            label: "Concepts",
          },
          {
            to: "/blog",
            position: "left",
            label: "Blog",
          },
          {
            href: "https://tidert.com/discord",
            position: "right",
            label: "Discord",
          },
          {
            href: "https://github.com/tidert/tidert",
            position: "right",
            className: "header-github-link",
            "aria-label": "GitHub repository",
          },
        ],
      },

      footer: {
        style: "light",
        logo: {
          alt: "TideRT",
          src: "img/tide-mark-light.svg",
          width: 30,
          height: 30,
          className: "brand-logo",
        },
        links: [
          {
            title: "Documentation",
            items: [
              { label: "Getting started", to: "/docs/language/getting-started" },
              { label: "Language reference", to: "/docs/language/" },
              { label: "Module reference", to: "/docs/reference/modules/" },
              { label: "Concepts", to: "/docs/concepts/" },
            ],
          },
          {
            title: "Build apps",
            items: [
              { label: "Tutorial", to: "/docs/tutorial/" },
              { label: "YAML building blocks", to: "/docs/concepts/yaml-surface" },
              { label: "Deployment", to: "/docs/deployment/" },
            ],
          },
          {
            title: "Project",
            items: [
              { label: "Versioning", to: "/docs/versioning" },
              { label: "GitHub", href: "https://github.com/tidert/tidert" },
              { label: "Issues", href: "https://github.com/tidert/tidert/issues" },
              { label: "Discord", href: "https://tidert.com/discord" },
              { label: "Discussions", href: "https://github.com/tidert/tidert/discussions" },
            ],
          },
        ],
        copyright: `© ${new Date().getFullYear()} TideRT`,
      },

      prism: {
        theme: prismThemes.oneLight,
        darkTheme: prismThemes.oneDark,
        additionalLanguages: [
          "bash",
          "yaml",
          "toml",
          "json",
          "diff",
          "ini",
          "docker",
          "python",
          "tsx",
        ],
      },

      mermaid: {
        // Force the dark palette in both color modes so diagrams stay
        // legible whether the docs page is light or dark - they are
        // self-contained dark cards either way.
        theme: { light: "dark", dark: "dark" },
        options: {
          fontFamily:
            "Inter, -apple-system, BlinkMacSystemFont, sans-serif",
          themeVariables: {
            // Brand palette
            primaryColor: "#1A1A1A",
            primaryTextColor: "#E6E6E6",
            primaryBorderColor: "#0D9488",
            secondaryColor: "#141414",
            secondaryTextColor: "#E6E6E6",
            secondaryBorderColor: "#3B82F6",
            tertiaryColor: "#0D0D0D",
            tertiaryTextColor: "#E6E6E6",
            tertiaryBorderColor: "#3B82F6",
            // Edges and labels
            lineColor: "#7C7C8A",
            textColor: "#E6E6E6",
            edgeLabelBackground: "#0D0D0D",
            // Default node colors (used when no classDef is applied)
            mainBkg: "#1A1A1A",
            secondBkg: "#141414",
            nodeBorder: "#0D9488",
            nodeTextColor: "#E6E6E6",
            // Subgraph / cluster colors
            clusterBkg: "rgba(167, 139, 250, 0.05)",
            clusterBorder: "#3B82F6",
            titleColor: "#E6E6E6",
            // Sequence diagram specifics
            actorBkg: "#1A1A1A",
            actorBorder: "#0D9488",
            actorTextColor: "#E6E6E6",
            actorLineColor: "#7C7C8A",
            signalColor: "#E6E6E6",
            signalTextColor: "#E6E6E6",
            labelBoxBkgColor: "#1A1A1A",
            labelBoxBorderColor: "#0D9488",
            labelTextColor: "#E6E6E6",
            loopTextColor: "#E6E6E6",
            noteBkgColor: "#0D0D0D",
            noteBorderColor: "#3B82F6",
            noteTextColor: "#E6E6E6",
            activationBkgColor: "#1A1A1A",
            activationBorderColor: "#0D9488",
            sequenceNumberColor: "#0D0D0D",
            // Page background stays transparent so the card sits on
            // the docs surface without a hard rectangle.
            background: "transparent",
          },
        },
      },

      colorMode: {
        defaultMode: "dark",
        disableSwitch: false,
        respectPrefersColorScheme: false,
      },

      tableOfContents: {
        minHeadingLevel: 2,
        maxHeadingLevel: 4,
      },

      docs: {
        sidebar: {
          hideable: true,
          autoCollapseCategories: false,
        },
      },
    }),
};

module.exports = config;
