import { NavLink, useLocation } from 'react-router-dom';
import { BrandMark } from '@/components/admin/BrandMark';
import { appConfig } from '@/lib/appConfig';
import { BellRing, FlaskConical, Activity, ArrowLeftRight, Boxes, GanttChart, Grid3x3, History, Key, KeyRound, Layers3, LayoutDashboard, Layers, LogOut, MessagesSquare, Network, Server, Settings as SettingsIcon, Stethoscope, Tag, Users as UsersIcon } from 'lucide-react';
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

const groups = [
  {
    label: 'Monitor',
    items: [
      { title: 'Overview', url: '/', icon: LayoutDashboard },
      { title: 'Traces', url: '/traces', icon: GanttChart },
      { title: 'Alerts', url: '/alerts', icon: BellRing },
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
      { title: 'Experiments', url: '/experiments', icon: FlaskConical },
      { title: 'Pivot', url: '/pivot', icon: Grid3x3 },
      { title: 'Compare', url: '/compare', icon: ArrowLeftRight },
    ],
  },
  {
    label: 'System',
    items: [
      { title: 'Audit', url: '/audit', icon: History },
      { title: 'Diagnostics', url: '/diagnostics', icon: Stethoscope },
      { title: 'Settings', url: '/settings', icon: SettingsIcon },
    ],
  },
];

export function AppSidebar() {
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
                        <item.icon className="h-4 w-4" />
                        {!collapsed && <span className="text-[13px]">{item.title}</span>}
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
