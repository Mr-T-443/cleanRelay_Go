import type { ReactNode } from 'react';
import {
  Activity,
  Check,
  Copy,
  Cpu,
  FileText,
  History,
  LayoutDashboard, RadioTower,
  MessageSquarePlus,
  Moon,
  Network,
  Settings as SettingsIcon,
  ShieldAlert,
  Sun,
  Terminal,
  Wifi,
  WifiOff,
} from 'lucide-react';
import { formatCount } from '../lib/api';
import type { DashboardState, NavTab } from '../types/api';

interface LayoutProps {
  state: DashboardState;
  activeTab: NavTab;
  onSelectTab: (tab: NavTab) => void;
  sseConnected: boolean;
  theme: 'dark' | 'light';
  onToggleTheme: () => void;
  copied: boolean;
  onCopyLink: () => void;
  children: ReactNode;
}

const NAV_GROUPS: Array<{
  title: string;
  items: Array<{ id: NavTab; label: string; icon: typeof LayoutDashboard }>;
}> = [
  {
    title: 'Control Plane',
    items: [
      { id: 'overview', label: 'Overview', icon: LayoutDashboard },
      { id: 'clients', label: 'MCP Clients', icon: Network },
      { id: 'terminal', label: 'Terminal', icon: Terminal },
    ],
  },
  {
    title: 'AI Operations',
    items: [
      { id: 'guidance', label: 'Live Guidance', icon: MessageSquarePlus },
      { id: 'approvals', label: 'Approvals & Safety', icon: ShieldAlert },
      { id: 'activity', label: 'MCP Activity', icon: Activity },
      { id: 'history', label: 'History', icon: History },
    ],
  },
  {
    title: 'Host & Config',
    items: [
      { id: 'system', label: 'System & Cache', icon: Cpu },
      { id: 'logs', label: 'Diagnostic Logs', icon: FileText },
      { id: 'settings', label: 'Settings & SSH', icon: SettingsIcon },
    ],
  },
];

const ALL_NAV_ITEMS = NAV_GROUPS.flatMap((g) => g.items);

function modeColors(mode: string) {
  return mode === 'yolo'
      ? { bg: 'rgba(239,68,68,0.14)', fg: '#f87171', border: 'rgba(239,68,68,0.38)' }
      : mode === 'permission'
        ? { bg: 'rgba(245,158,11,0.14)', fg: '#fbbf24', border: 'rgba(245,158,11,0.38)' }
        : { bg: 'rgba(56,189,248,0.14)', fg: '#38bdf8', border: 'rgba(56,189,248,0.38)' };
}

export function Layout({
  state,
  activeTab,
  onSelectTab,
  sseConnected,
  theme,
  onToggleTheme,
  copied,
  onCopyLink,
  children,
}: LayoutProps) {
  const mode = state.settings.mode;
  const modeStyle = modeColors(mode);
  const runningTerms = state.execs.filter((e) => e.status === 'running').length;
  const runningCmds = (state.active_execs ?? []).length;
  const isTerminalView = activeTab === 'terminal';

  function getBadge(id: NavTab): { text: string; tone: 'amber' | 'sky' | 'emerald' } | null {
    if (id === 'approvals' && state.pending.length > 0) {
      return { text: String(state.pending.length), tone: 'amber' };
    }
    if (id === 'guidance' && (state.inbox?.counts.pending ?? 0) > 0) {
      return { text: String(state.inbox?.counts.pending ?? 0), tone: 'amber' };
    }
    if (id === 'clients' && state.clients.length > 0) {
      return { text: String(state.clients.length), tone: 'emerald' };
    }
    if (id === 'terminal' && runningTerms > 0) {
      return { text: String(runningTerms), tone: 'sky' };
    }
    if (id === 'history' && (state.history_stats?.total_entries ?? 0) > 0) {
      return { text: formatCount(state.history_stats?.total_entries ?? 0), tone: 'sky' };
    }
    return null;
  }

  function renderNavigation() {
    return (
      <>
        <aside
          className="hidden w-56 shrink-0 flex-col border-r md:flex"
          style={{ backgroundColor: 'var(--bg-sidebar)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex items-center gap-2.5 border-b px-4 py-3.5" style={{ borderColor: 'var(--border-subtle)' }}>
            <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/15 font-mono-code text-sm font-bold text-sky-400">
              <RadioTower size={20}/>
            </div>
            <div className="min-w-0">
              <div className="text-sm font-semibold tracking-tight">CleanRelay</div>
              <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                v{state.version} · {state.platform}
              </div>
            </div>
          </div>

          <nav className="flex-1 space-y-4 overflow-y-auto px-3 py-3">
            {NAV_GROUPS.map((group) => (
              <div key={group.title}>
                <div
                  className="mb-1.5 px-2.5 text-[10px] font-semibold uppercase tracking-wider"
                  style={{ color: 'var(--text-muted)' }}
                >
                  {group.title}
                </div>
                <div className="space-y-0.5">
                  {group.items.map(({ id, label, icon: Icon }) => {
                    const active = activeTab === id;
                    const badge = getBadge(id);
                    return (
                      <button
                        key={id}
                        aria-current={active ? "page" : undefined}
                        type="button"
                        onClick={() => onSelectTab(id)}
                        className="flex w-full items-center justify-between rounded-lg px-2.5 py-2 text-left text-[13px] font-medium transition-colors cursor-pointer"
                        style={{
                          backgroundColor: active ? 'rgba(56, 189, 248, 0.13)' : 'transparent',
                          color: active ? 'var(--accent)' : 'var(--text-secondary)',
                        }}
                      >
                        <span className="flex items-center gap-2.5 truncate">
                          <Icon className="h-4 w-4 shrink-0" />
                          <span className="truncate">{label}</span>
                        </span>
                        {badge && (
                          <span
                            className={`rounded-full px-1.5 py-0.5 font-mono-code text-[10px] font-bold tabular-nums ${
                              badge.tone === 'amber'
                                ? 'bg-amber-500/20 text-amber-400'
                                : badge.tone === 'emerald'
                                  ? 'bg-emerald-500/20 text-emerald-400'
                                  : 'bg-sky-500/20 text-sky-400'
                            }`}
                          >
                            {badge.text}
                          </span>
                        )}
                      </button>
                    );
                  })}
                </div>
              </div>
            ))}
          </nav>

          <div className="border-t p-3 text-xs" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
            <div className="truncate font-mono-code text-[11px]" title={state.settings.project_root}>
              {state.settings.project_root}
            </div>
            <div className="mt-1 flex items-center justify-between font-mono-code text-[11px] tabular-nums">
              <span className="truncate">{state.host_info.static.hostname || 'local'}</span>
              <span>PID {state.runtime.pid}</span>
            </div>
          </div>
        </aside>
      </>
    );
  }

  function renderConnection() {
    return (
      <>
        <span
          className="hidden items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-mono-code text-[11px] lg:inline-flex"
          style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-secondary)' }}
        >
          {state.mcp_url
            ? state.restart_tunnel === 'Tailscale' || state.tunnel.status === 'disabled'
              ? state.restart_tunnel || 'External HTTPS'
              : `Tunnel: ${state.tunnel.status}`
            : `Port ${state.connection_modes.port}`}
        </span>
      </>
    );
  }

  function renderHeaderActions() {
    return (
      <>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onCopyLink}
            disabled={!state.mcp_url && !state.connection_modes.local_mcp_url}
            className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-semibold transition hover:opacity-90 disabled:opacity-40 cursor-pointer"
            style={{
              backgroundColor: copied ? 'var(--ok)' : 'var(--accent-strong)',
              borderColor: copied ? 'var(--ok)' : 'var(--accent)',
              color: '#fff',
            }}
          >
            {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
            {copied ? 'Copied' : 'Copy MCP URL'}
          </button>

          <button
            type="button"
            onClick={onToggleTheme}
            aria-label="Toggle theme"
            className="rounded-lg border p-1.5 transition hover:opacity-80 cursor-pointer"
            style={{
              backgroundColor: 'var(--bg-elevated)',
              borderColor: 'var(--border-subtle)',
              color: 'var(--text-secondary)',
            }}
          >
            {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
          </button>
        </div>
      </>
    );
  }

  return (
    <div className="flex h-full w-full overflow-hidden">
      {renderNavigation()}

      <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
        <header
          className="flex shrink-0 flex-wrap items-center justify-between gap-2.5 border-b px-4 py-2.5 sm:px-5"
          style={{ backgroundColor: 'var(--bg-sidebar)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex flex-wrap items-center gap-2.5">
            <select
              aria-label="Navigate section"
              value={activeTab}
              onChange={(e) => onSelectTab(e.target.value as NavTab)}
              className="rounded-lg border px-2.5 py-1.5 text-sm md:hidden"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
            >
              {ALL_NAV_ITEMS.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.label}
                </option>
              ))}
            </select>

            <span
              className="rounded-full border px-2.5 py-0.5 text-[11px] font-bold uppercase tracking-wide"
              style={{ backgroundColor: modeStyle.bg, color: modeStyle.fg, borderColor: modeStyle.border }}
            >
              {mode}
            </span>

            {state.settings.allow_sudo && (
              <span className="rounded-full border border-amber-500/50 bg-amber-500/15 px-2.5 py-0.5 text-[10px] font-bold uppercase text-amber-300">
                SUDO ON
              </span>
            )}

            {runningCmds > 0 && (
              <button
                type="button"
                onClick={() => onSelectTab('activity')}
                className="flex items-center gap-1.5 rounded-full border border-sky-500/40 bg-sky-500/15 px-2.5 py-0.5 text-[11px] font-semibold text-sky-300 cursor-pointer"
              >
                <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-sky-400" />
                {runningCmds} running cmd
              </button>
            )}

            <span
              className="flex items-center gap-1.5 text-xs font-medium"
              style={{ color: sseConnected ? 'var(--ok)' : 'var(--warn)' }}
            >
              {sseConnected ? <Wifi className="h-3.5 w-3.5" /> : <WifiOff className="h-3.5 w-3.5" />}
              <span className="hidden sm:inline">{sseConnected ? 'Live' : 'Reconnecting'}</span>
            </span>

            {renderConnection()}
          </div>

          {renderHeaderActions()}
        </header>

        <main
          className={
            isTerminalView
              ? 'flex-1 overflow-hidden p-0'
              : 'flex-1 overflow-y-auto p-4 sm:p-6'
          }
        >
          <div className={isTerminalView ? 'h-full w-full' : 'mx-auto max-w-7xl space-y-5'}>{children}</div>
        </main>
      </div>
    </div>
  );
}
