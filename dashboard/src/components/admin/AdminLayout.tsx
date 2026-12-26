import { Outlet, useLocation } from 'react-router-dom';
import { useState } from 'react';
import { SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar';
import { AppSidebar, groups } from './AppSidebar';
import { Moon, Search, Sun } from 'lucide-react';
import { saveTheme, storedTheme, type Theme } from '@/lib/theme';

function useSection() {
  const { pathname } = useLocation();
  let best: { title: string; url: string; icon: typeof Search } | null = null;
  for (const g of groups) {
    for (const item of g.items) {
      const hit = item.url === '/' ? pathname === '/' : pathname === item.url || pathname.startsWith(item.url + '/');
      if (hit && (!best || item.url.length > best.url.length)) best = item;
    }
  }
  return best;
}

function ThemeToggle() {
  const [theme, setTheme] = useState<Theme>(storedTheme);
  const next: Theme = theme === 'dark' ? 'light' : 'dark';
  return (
    <button
      type="button"
      onClick={() => {
        saveTheme(next);
        setTheme(next);
      }}
      aria-label={next === 'dark' ? 'Switch to dark mode' : 'Switch to light mode'}
      title={next === 'dark' ? 'Dark mode' : 'Light mode'}
      className="grid h-8 w-8 place-items-center rounded-md border border-border text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
    >
      {theme === 'dark' ? <Sun className="h-3.5 w-3.5" /> : <Moon className="h-3.5 w-3.5" />}
    </button>
  );
}

export default function AdminLayout() {
  const section = useSection();
  return (
    <SidebarProvider>
      <div className="flex min-h-screen w-full bg-background">
        <AppSidebar />

        <div className="flex min-w-0 flex-1 flex-col">
          <header className="sticky top-0 z-30 flex h-12 items-center gap-3 border-b border-border/70 bg-background/85 px-4 backdrop-blur-md">
            <SidebarTrigger className="text-muted-foreground hover:text-foreground" />
            {section && (
              <nav aria-label="Breadcrumb" className="flex min-w-0 items-center gap-2 text-[13px] font-medium text-foreground">
                <section.icon className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
                <span className="truncate">{section.title}</span>
              </nav>
            )}
            <div className="ml-auto flex items-center gap-2">
              <div className="relative hidden md:block">
                <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
                <input
                  placeholder="Search…  ⌘K"
                  className="h-8 w-64 rounded-md border border-border bg-background pl-8 pr-3 text-[13px] text-foreground placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
                />
              </div>
              <div className="flex h-8 items-center gap-2 rounded-md border border-border px-2.5 text-[13px] text-muted-foreground">
                <span className="dot-pulse text-success" />
                <span className="text-foreground">Operational</span>
              </div>
              <ThemeToggle />
            </div>
          </header>

          <main className="flex-1 overflow-auto">
            <Outlet />
          </main>
        </div>
      </div>
    </SidebarProvider>
  );
}
