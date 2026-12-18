import { useEffect, useRef, useState } from "react";
import type { ReactNode } from 'react';
import {
  Activity,
  Check,
  Copy,
  Cpu,
  FileText,
  History,
  LayoutDashboard, RadioTower, Search, PanelLeft, ArrowUpRight,
  MessageSquarePlus,
  Moon,
  Network,
  Settings as SettingsIcon,
  ShieldAlert,
  Sun,
  Terminal,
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
    title: 'Workspace',
    items: [
      { id: 'overview', label: 'Overview', icon: LayoutDashboard },
      { id: 'clients', label: 'MCP Clients', icon: Network },
      { id: 'terminal', label: 'Terminal', icon: Terminal },
    ],
  },
  {
    title: 'Operations',
    items: [
      { id: 'guidance', label: 'Live Guidance', icon: MessageSquarePlus },
      { id: 'approvals', label: 'Approvals & Safety', icon: ShieldAlert },
      { id: 'activity', label: 'MCP Activity', icon: Activity },
      { id: 'history', label: 'History', icon: History },
    ],
  },
  {
    title: 'Administration',
    items: [
      { id: 'system', label: 'System', icon: Cpu },
      { id: 'logs', label: 'Logs', icon: FileText },
      { id: 'settings', label: 'Settings & SSH', icon: SettingsIcon },
    ],
  },
];

const ALL_NAV_ITEMS = NAV_GROUPS.flatMap((g) => g.items);

type Item = (typeof ALL_NAV_ITEMS)[number];

function Switcher({select}: {select: LayoutProps['onSelectTab']}) {
  const ref = useRef<HTMLDialogElement>(null);
  const [query, setQuery] = useState('');
  const matches = ALL_NAV_ITEMS.filter(item => item.label.toLowerCase().includes(query.trim().toLowerCase()));

  useEffect(() => {
    function shortcut(event: KeyboardEvent) {
      if (!(event.ctrlKey || event.metaKey) || event.key.toLowerCase() !== 'k') return;
      event.preventDefault();
      ref.current?.showModal();
    }
    window.addEventListener('keydown', shortcut);
    return () => window.removeEventListener('keydown', shortcut);
  }, []);

  function choose(item: Item) {
    ref.current?.close();
    select(item.id);
  }

  return <>
    <button className="jump" onClick={() => ref.current?.showModal()} aria-label="Go to section">
      <Search size={15}/> Go to… <kbd>Ctrl K</kbd>
    </button>
    <dialog ref={ref} className="switcher" aria-label="Go to section" onClose={() => setQuery('')}
      onClick={e => { if (e.target === e.currentTarget) ref.current?.close(); }}>
      <div>
        <input autoFocus value={query} onChange={e => setQuery(e.target.value)} placeholder="Find a section…"
          aria-label="Find a section" onKeyDown={e => {if (e.key === 'Enter' && matches.length) choose(matches[0]);}} />
        {matches.map(item => <button key={item.id} onClick={() => choose(item)}>
          <item.icon size={16}/>{item.label}<ArrowUpRight size={15}/>
        </button>)}
        {!matches.length && <p className="p-4 text-sm">No matching sections</p>}
      </div>
    </dialog>
  </>;
}

function connectionLabel(state: DashboardState) {
  if (!state.mcp_url) return 'Port ' + state.connection_modes.port;
  if (state.restart_tunnel) return state.restart_tunnel;
  return state.tunnel.status === 'disabled' ? 'External HTTPS' : state.tunnel.status;
}

function Sidebar({state, activeTab, onSelectTab}: LayoutProps) {
  const counts: Partial<Record<NavTab, number>> = {
    approvals: state.pending.length,
    guidance: state.inbox?.counts.pending,
    clients: state.clients.length,
    terminal: state.execs.filter(e => e.status === 'running').length,
    history: state.history_stats?.total_entries,
  };
  return <aside className="rail">
    <div className="wordmark"><RadioTower size={23} strokeWidth={2.2}/>CleanRelay <small>v{state.version}</small></div>
    <Switcher select={onSelectTab} />
    <nav aria-label="Sections">
      {NAV_GROUPS.map(group => <div key={group.title}>
        <h2>{group.title}</h2>
        {group.items.map(({id, icon:Icon, label}) => <button key={id} aria-label={label}
          onClick={() => onSelectTab(id)} aria-current={activeTab === id ? 'page' : undefined}>
          <Icon size={16} />{label}
          {!!counts[id] && <small data-tab={id}>{formatCount(counts[id]!)}</small>}
        </button>)}
      </div>)}
    </nav>
    <footer>
      <strong>{state.host_info.static.hostname || 'local'}</strong>
      <span className="truncate" title={state.settings.project_root}>{state.settings.project_root}</span>
      <span>{state.platform} · PID {state.runtime.pid}</span>
    </footer>
  </aside>;
}

function TopBar({state, activeTab, onSelectTab, theme, onToggleTheme, sseConnected, copied, onCopyLink}: LayoutProps) {
  const running = state.active_execs?.length ?? 0;
  return <header className="topbar">
    <div className="mobile-nav">
      <PanelLeft size={16}/>
      <select aria-label="Navigate section" value={activeTab} onChange={e => onSelectTab(e.target.value as NavTab)}>
        {ALL_NAV_ITEMS.map(item => <option key={item.id} value={item.id}>{item.label}</option>)}
      </select>
    </div>
    <div className="connection">
      <span className="status-dot" data-live={sseConnected} />
      <span role="status">{sseConnected ? 'Live' : 'Reconnecting'}</span>
      <span className="connection-type">{connectionLabel(state)}</span>
    </div>
    <button className="mode-name" data-mode={state.settings.mode} onClick={() => onSelectTab('overview')}>
      {state.settings.mode}{state.settings.allow_sudo && ' · Sudo on'}
    </button>
    {running > 0 && <button className="running" onClick={() => onSelectTab('activity')}>{running} running</button>}
    <div className="bar-actions">
      <button aria-label="Toggle theme" onClick={onToggleTheme}>{theme === 'dark' ? <Sun size={17}/> : <Moon size={17}/>}</button>
      <button className="copy-url" onClick={onCopyLink} disabled={!state.mcp_url && !state.connection_modes.local_mcp_url}
        aria-label={copied ? 'Copied' : 'Copy MCP URL'}>
        {copied ? <Check size={15}/> : <Copy size={15}/>} <span>{copied ? 'Copied' : 'Copy MCP URL'}</span>
      </button>
    </div>
  </header>;
}

export function Layout(props: LayoutProps) {
  const terminal = props.activeTab === 'terminal';
  const main = useRef<HTMLElement>(null);
  useEffect(() => { main.current?.scrollTo(0,0); }, [props.activeTab]);
  const item = ALL_NAV_ITEMS.find(item => item.id === props.activeTab);
  const title = !['overview', 'activity', 'guidance', 'terminal'].includes(props.activeTab);
  return <div className="flex h-full w-full overflow-hidden">
    <Sidebar {...props}/>
    <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
      <TopBar {...props}/>
      <main ref={main} className={terminal ? 'flex-1 overflow-hidden' : 'workspace flex-1 overflow-y-auto'}>
        <div className={terminal ? 'h-full w-full' : 'mx-auto max-w-7xl space-y-5'}>
          {title && <div className="section-lead"><h1>{item?.label}</h1></div>}
          {props.children}
        </div>
      </main>
    </div>
  </div>;
}
