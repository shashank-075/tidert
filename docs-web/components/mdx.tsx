import defaultMdxComponents from 'fumadocs-ui/mdx';
import type { MDXComponents } from 'mdx/types';
import { BookOpen, Boxes, Plug, Waypoints } from 'lucide-react';
import { Mermaid } from '@/components/mermaid';
import { Endpoint } from '@/components/endpoint';
import { TypeTable } from 'fumadocs-ui/components/type-table';

export function getMDXComponents(components?: MDXComponents) {
  return {
    ...defaultMdxComponents,
    BookOpen,
    Mermaid,
    Endpoint,
    TypeTable,
    Boxes,
    Plug,
    Waypoints,
    ...components,
  } satisfies MDXComponents;
}

export const useMDXComponents = getMDXComponents;

declare global {
  type MDXProvidedComponents = ReturnType<typeof getMDXComponents>;
}
