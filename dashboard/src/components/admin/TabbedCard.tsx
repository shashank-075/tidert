import { ReactNode, useState } from "react";
import { Link } from "react-router-dom";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { cn } from "@/lib/utils";

export type CardTab = {
  value: string;
  label: string;
  badge?: ReactNode;
  action?: ReactNode;
  content: ReactNode;
  flush?: boolean;
  keepMounted?: boolean;
};

export function TabbedCard({
  label,
  tabs,
  className,
  value: controlled,
  onValueChange,
}: {
  label: string;
  tabs: CardTab[];
  className?: string;
  value?: string;
  onValueChange?: (value: string) => void;
}) {
  const [own, setOwn] = useState(tabs[0]?.value ?? "");
  const value = controlled ?? own;
  const setValue = (v: string) => {
    setOwn(v);
    onValueChange?.(v);
  };
  const current = tabs.find((t) => t.value === value) ?? tabs[0];
  if (!current) return null;
  return (
    <Tabs value={current.value} onValueChange={setValue} className={cn("surface rounded-lg", className)}>
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-4">
        <TabsList aria-label={label} className="h-auto gap-5 rounded-none bg-transparent p-0">
          {tabs.map((t) => (
            <TabsTrigger
              key={t.value}
              value={t.value}
              className="-mb-px gap-2 rounded-none border-b-2 border-transparent bg-transparent px-0 py-3 text-sm font-medium text-muted-foreground shadow-none hover:text-foreground data-[state=active]:border-primary data-[state=active]:bg-transparent data-[state=active]:text-foreground data-[state=active]:shadow-none"
            >
              {t.label}
              {t.badge}
            </TabsTrigger>
          ))}
        </TabsList>
        {current.action && <div className="py-2">{current.action}</div>}
      </div>
      {tabs.map((t) => (
        <TabsContent key={t.value} value={t.value} forceMount={t.keepMounted || undefined} className={cn("mt-0 data-[state=inactive]:hidden", t.flush ? "p-0" : "p-4")}>
          {t.content}
        </TabsContent>
      ))}
    </Tabs>
  );
}

export function TabCount({ value, tone }: { value: ReactNode; tone?: "muted" | "warning" | "destructive" | "success" }) {
  return (
    <span
      className={cn(
        "rounded-full px-1.5 font-mono text-[10px] tabular-nums",
        tone === "destructive" ? "bg-destructive/15 text-destructive"
          : tone === "warning" ? "bg-warning/15 text-warning"
            : tone === "success" ? "bg-success/15 text-success"
              : "bg-muted text-muted-foreground",
      )}
    >
      {value}
    </span>
  );
}

export function TabLink({ to, children }: { to: string; children: ReactNode }) {
  return <Link to={to} className="font-mono text-[11px] text-muted-foreground hover:text-foreground">{children}</Link>;
}
