import { NavLink, useLocation } from 'react-router-dom';
import { BrandMark } from '@/components/admin/BrandMark';
import { appConfig } from '@/lib/appConfig';
import { BellRing, Database, FlaskConical, Activity, ArrowLeftRight, Boxes, GanttChart, Grid3x3, History, Key, KeyRound, Layers3, LayoutDashboard, Layers, LogOut, MessagesSquare, Network, Server, Settings as SettingsIcon, Stethoscope, Tag, Users as UsersIcon } from 'lucide-react';
import { extensionNav } from '@/lib/extensions';
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from '@/components/ui/sidebar';
import { setApiToken } from '@/lib/api/client';
import { useAlerts } from '@/lib/api/alerts';

const baseGroups = [
  {
    label: 'Monitor',
    items: [
      { title: 'Overview', url: '/', icon: LayoutDashboard },
      { title: 'Traces', url: '/traces', icon: GanttChart },
      { title: 'Sessions', url: '/sessions', icon: MessagesSquare },
      { title: 'Usage', url: '/usage', icon: Activity },
      { title: 'Users', url: '/users', icon: UsersIcon },
      { title: 'Apps', url: '/apps', icon: Layers3 },
    ],
  },
  {
    label: 'Configure',
    items: [
      { title: 'Providers', url: '/providers', icon: Server },
      { title: 'Credentials', url: '/credentials', icon: KeyRound },
      { title: 'Models', url: '/models', icon: Boxes },
      { title: 'Routing', url: '/routing', icon: Network },
      { title: 'Categories', url: '/categories', icon: Tag },
      { title: 'Plans', url: '/plans', icon: Layers },
      { title: 'API Keys', url: '/api-keys', icon: Key },
    ],
  },
  {
    label: 'Analyze',
    items: [
      { title: 'Datasets', url: '/datasets', icon: Database },
      { title: 'Experiments', url: '/experiments', icon: FlaskConical },
      { title: 'Pivot', url: '/pivot', icon: Grid3x3 },
      { title: 'Compare', url: '/compare', icon: ArrowLeftRight },
    ],
  },
  {
    label: 'System',
    items: [
      { title: 'Alerts', url: '/alerts', icon: BellRing },
      { title: 'Audit', url: '/audit', icon: History },
      { title: 'Diagnostics', url: '/diagnostics', icon: Stethoscope },
      { title: 'Settings', url: '/settings', icon: SettingsIcon },
    ],
  },
];

const groups = baseGroups.map((g) => {
  const items = [...g.items];
  for (const n of extensionNav.filter((x) => x.section === g.label)) {
    const at = items.findIndex((it) => it.title === n.after);
    items.splice(at < 0 ? items.length : at + 1, 0, { title: n.title, url: n.url, icon: n.icon });
  }
  return { ...g, items };
});

/** How many enabled rules are firing now: Alerts sits low in System, so a firing rule shows on every page. */
function useFiringRules() {
  const q = useAlerts();
  return (q.data?.rules ?? []).filter((r) => r.enabled && r.state === 'firing').length;
}

export function AppSidebar() {
  const firing = useFiringRules();
  const { state } = useSidebar();
  const collapsed = state === 'collapsed';
  const { pathname } = useLocation();
  const isActive = (url: string) => (url === '/' ? pathname === '/' : pathname.startsWith(url));

  return (
    <Sidebar collapsible="icon" className="border-r border-sidebar-border">
      <SidebarHeader className="border-b border-sidebar-border">
        <div className="flex items-center gap-2 px-2 py-3">
          <BrandMark className="shrink-0" />
          {!collapsed && (
            <div className="flex min-w-0 flex-col gap-1 leading-none">
              <span className="truncate text-sm font-semibold tracking-tight text-sidebar-accent-foreground">{appConfig().brand.name}</span>
              <span className="text-[10px] font-mono uppercase tracking-wider text-muted-foreground">{appConfig().brand.tagline}</span>
            </div>
          )}
        </div>
      </SidebarHeader>

      <SidebarContent>
        {groups.map((group) => (
          <SidebarGroup key={group.label} className="py-1">
            <SidebarGroupLabel className="text-[10px] font-mono uppercase tracking-wider">{group.label}</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {group.items.map((item) => (
                  <SidebarMenuItem key={item.url}>
                    <SidebarMenuButton asChild isActive={isActive(item.url)} tooltip={collapsed ? item.title : undefined}>
                      <NavLink to={item.url} end={item.url === '/'} className="group">
                        <span className="relative">
                          <item.icon className="h-4 w-4" />
                          {collapsed && item.url === '/alerts' && firing > 0 && (
                            <span className="absolute -right-1 -top-1 h-2 w-2 rounded-full bg-destructive" aria-hidden />
                          )}
                        </span>
                        {!collapsed && <span className="text-[13px]">{item.title}</span>}
                        {!collapsed && item.url === '/alerts' && firing > 0 && (
                          <span className="ml-auto rounded-full bg-destructive/15 px-1.5 text-[10px] font-medium text-destructive" title={`${firing} rule${firing === 1 ? '' : 's'} firing`}>
                            {firing} firing
                          </span>
                        )}
                      </NavLink>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        ))}
      </SidebarContent>

      <SidebarFooter className="border-t border-sidebar-border">
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              onClick={() => {
                setApiToken(null);
                // Hard reload so the TokenGate re-mounts cleanly and
                // no stale TanStack Query cache holds onto admin data.
                location.reload();
              }}
              tooltip={collapsed ? 'Sign out' : undefined}
              className="text-muted-foreground hover:text-destructive hover:bg-destructive/10"
            >
              <LogOut className="h-4 w-4" />
              {!collapsed && <span className="text-[13px]">Sign out</span>}
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarFooter>
    </Sidebar>
  );
}
