import { useCallback, useState } from 'react';
import { ErrorBoundary } from './components/ErrorBoundary';
import { Layout } from './components/Layout';
import { useDashboard } from './hooks/useDashboard';
import { copyToClipboard } from './lib/api';
import type { NavTab } from './types/api';
import { ActivityView } from './views/ActivityView';
import { ApprovalsView } from './views/ApprovalsView';
import { ClientsView } from './views/ClientsView';
import { GuidanceView } from './views/GuidanceView';
import { HistoryView } from './views/HistoryView';
import { LogsView } from './views/LogsView';
import { OverviewView } from './views/OverviewView';
import { SettingsView } from './views/SettingsView';
import { SystemView } from './views/SystemView';
import { TerminalView } from './views/TerminalView';

export function App() {
  const { state, sseConnected, toasts, theme, toggleTheme, notify, refresh } = useDashboard();
  const [activeTab, setActiveTab] = useState<NavTab>('overview');
  const [copied, setCopied] = useState(false);

  const copyUrl = useCallback(
    async (url: string, label = 'MCP URL') => {
      if (!url) {
        notify(`No ${label} available to copy`, 'error');
        return;
      }
      const ok = await copyToClipboard(url);
      if (ok) {
        setCopied(true);
        notify(`${label} copied to clipboard`, 'ok');
        window.setTimeout(() => setCopied(false), 1800);
      } else {
        notify('Clipboard access blocked — select and copy manually', 'error');
      }
    },
    [notify],
  );

  if (!state) {
    return (
      <div className="flex h-full items-center justify-center text-sm" style={{ color: 'var(--text-secondary)' }}>
        Connecting to cleanRelay_Go control plane...
      </div>
    );
  }

  const primaryUrl = state.mcp_url || state.connection_modes.local_mcp_url;

  return (
    <>
      <Layout
        state={state}
        activeTab={activeTab}
        onSelectTab={setActiveTab}
        sseConnected={sseConnected}
        theme={theme}
        onToggleTheme={toggleTheme}
        copied={copied}
        onCopyLink={() => void copyUrl(primaryUrl, 'MCP URL')}
      >
        {activeTab !== 'terminal' && (
          <ErrorBoundary resetKey={activeTab}>
            {activeTab === 'overview' && (
              <OverviewView
                state={state}
                theme={theme}
                onNotify={notify}
                onRefresh={() => void refresh()}
                onNavigate={setActiveTab}
                onCopyUrl={(u, label) => void copyUrl(u, label)}
              />
            )}
            {activeTab === 'clients' && (
              <ClientsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'guidance' && (
              <GuidanceView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'approvals' && (
              <ApprovalsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'activity' && (
              <ActivityView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'history' && <HistoryView state={state} onNotify={notify} />}
            {activeTab === 'system' && (
              <SystemView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'logs' && (
              <LogsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
            {activeTab === 'settings' && (
              <SettingsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
            )}
          </ErrorBoundary>
        )}

        <div className={activeTab === 'terminal' ? 'h-full w-full' : 'hidden'}>
          <ErrorBoundary resetKey="terminal">
            <TerminalView
              state={state}
              isVisible={activeTab === 'terminal'}
              onNotify={notify}
              onRefresh={() => void refresh()}
            />
          </ErrorBoundary>
        </div>
      </Layout>

      {toasts.length > 0 && (
        <div className="fixed right-4 bottom-4 z-50 flex flex-col gap-2">
          {toasts.map((t) => (
            <div
              key={t.id}
              className="rounded-lg border px-3.5 py-2 text-xs font-medium shadow-lg"
              style={{
                backgroundColor: 'var(--bg-card)',
                borderColor:
                  t.tone === 'error' ? 'var(--danger)' : t.tone === 'ok' ? 'var(--ok)' : 'var(--accent)',
              }}
            >
              {t.message}
            </div>
          ))}
        </div>
      )}
    </>
  );
}
