'use client';
import { useEffect, useId, useState } from 'react';
import { useTheme } from 'next-themes';

export function Mermaid({ chart }: { chart: string }) {
  const id = useId().replace(/[^a-zA-Z0-9]/g, '');
  const { resolvedTheme } = useTheme();
  const [svg, setSvg] = useState('');

  useEffect(() => {
    let alive = true;
    import('mermaid').then(async ({ default: mermaid }) => {
      const dark = resolvedTheme === 'dark';
      mermaid.initialize({
        startOnLoad: false,
        securityLevel: 'strict',
        fontFamily: 'inherit',
        theme: 'base',
        themeVariables: {
          darkMode: dark,
          background: 'transparent',
          primaryColor: dark ? '#1b2a3d' : '#eef5ff',
          primaryBorderColor: dark ? '#3d97ff' : '#0068d6',
          primaryTextColor: dark ? '#e6edf3' : '#0a0a0a',
          lineColor: dark ? '#7d8590' : '#8c959f',
          secondaryColor: dark ? '#22272e' : '#f6f8fa',
          tertiaryColor: dark ? '#22272e' : '#ffffff',
          fontSize: '14px',
        },
      });
      const source = chart
        .replaceAll('\\n', '\n')
        .split('\n')
        .filter((line, _, all) => /^\s*classDiagram/.test(all[0] ?? '') || !/^\s*(classDef|class|style)\s/.test(line))
        .join('\n');
      const { svg } = await mermaid.render(`m${id}${dark ? 'd' : 'l'}`, source);
      if (alive) setSvg(svg);
    });
    return () => {
      alive = false;
    };
  }, [chart, id, resolvedTheme]);

  return <div className="my-6 flex justify-center overflow-x-auto rounded-xl border bg-fd-card p-6 [&_svg]:max-w-full" dangerouslySetInnerHTML={{ __html: svg }} />;
}
