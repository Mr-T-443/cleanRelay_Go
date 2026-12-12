import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Eraser,
  Minus,
  Pencil,
  Plus,
  RotateCcw,
  Server,
  Square,
  Terminal as TermIcon,
  X,
} from 'lucide-react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';
import { apiRequest, getAdminSecret } from '../lib/api';
import type { DashboardState, ExecSession } from '../types/api';

interface TerminalViewProps {
  state: DashboardState;
  isVisible: boolean;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

interface TerminalPaneProps {
  session: ExecSession;
  active: boolean;
  isViewVisible: boolean;
  fontSize: number;
  clearTrigger: number;
  onStatusChange: (id: string, status: 'connecting' | 'connected' | 'reconnecting' | 'closed') => void;
}

function TerminalPane({
  session,
  active,
  isViewVisible,
  fontSize,
  clearTrigger,
  onStatusChange,
}: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<(() => void) | null>(null);
  const sessionStatusRef = useRef(session.status);
  sessionStatusRef.current = session.status;

  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;

    const term = new Terminal({
      cursorBlink: true,
      fontSize,
      lineHeight: 1.18,
      scrollback: 8000,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      theme: {
        background: '#090b10',
        foreground: '#e2e8f0',
        cursor: '#38bdf8',
        selectionBackground: 'rgba(56, 189, 248, 0.28)',
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    termRef.current = term;

    let ws: WebSocket | null = null;
    let disposed = false;
    let attempts = 0;
    let reconnectTimer: number | null = null;
    let hasConnectedOnce = false;

    const syncSize = () => {
      if (disposed || el.clientWidth < 40 || el.clientHeight < 40) return;
      try {
        fit.fit();
        if (ws && ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
        }
      } catch {
        // Ignore hidden geometry transitions
      }
    };
    fitRef.current = syncSize;

    const connect = () => {
      if (disposed) return;
      onStatusChange(session.id, hasConnectedOnce ? 'reconnecting' : 'connecting');
      const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
      const wsUrl = `${proto}//${window.location.host}/api/ws/terminal?admin=${encodeURIComponent(getAdminSecret())}&id=${encodeURIComponent(session.id)}`;
      const sock = new WebSocket(wsUrl);
      sock.binaryType = 'arraybuffer';
      ws = sock;

      sock.onopen = () => {
        if (disposed) return;
        attempts = 0;
        onStatusChange(session.id, 'connected');
        if (hasConnectedOnce) {
          term.write('\r\n\x1b[32m[reconnected]\x1b[0m\r\n');
        }
        hasConnectedOnce = true;
        syncSize();
        term.focus();
      };

      sock.onmessage = (ev) => {
        if (disposed) return;
        if (ev.data instanceof ArrayBuffer) {
          term.write(new Uint8Array(ev.data));
        } else {
          term.write(String(ev.data));
        }
      };

      sock.onclose = () => {
        if (disposed) return;
        if (sessionStatusRef.current === 'running' && attempts < 6) {
          attempts++;
          const delay = Math.min(8000, 500 * Math.pow(2, attempts - 1));
          onStatusChange(session.id, 'reconnecting');
          reconnectTimer = window.setTimeout(connect, delay);
          return;
        }
        onStatusChange(session.id, 'closed');
        term.write('\r\n\x1b[90m[session closed]\x1b[0m\r\n');
      };
    };

    const dataSub = term.onData((data) => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'input', data }));
      }
    });

    const ro = new ResizeObserver(() => syncSize());
    ro.observe(el);
    connect();

    return () => {
      disposed = true;
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
      ro.disconnect();
      dataSub.dispose();
      fitRef.current = null;
      termRef.current = null;
      ws?.close();
      term.dispose();
    };
    // Mount once per session.id so switching tabs never tears down xterm or the WebSocket
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session.id]);

  useEffect(() => {
    if (!termRef.current) return;
    termRef.current.options.fontSize = fontSize;
    fitRef.current?.();
  }, [fontSize]);

  useEffect(() => {
    if (clearTrigger > 0) {
      termRef.current?.clear();
    }
  }, [clearTrigger]);

  useEffect(() => {
    if (!active || !isViewVisible) return;
    const raf = requestAnimationFrame(() => {
      fitRef.current?.();
      termRef.current?.focus();
    });
    return () => cancelAnimationFrame(raf);
  }, [active, isViewVisible]);

  return (
    <div
      className={active ? 'h-full w-full p-2' : 'hidden'}
      style={{ backgroundColor: '#090b10' }}
    >
      <div ref={hostRef} className="h-full w-full overflow-hidden" />
    </div>
  );
}

export function TerminalView({ state, isVisible, onNotify, onRefresh }: TerminalViewProps) {
  const [activeId, setActiveId] = useState<string>('');
  const [selectedProfile, setSelectedProfile] = useState<string>('');
  const [fontSize, setFontSize] = useState<number>(13);
  const [wsStates, setWsStates] = useState<Record<string, 'connecting' | 'connected' | 'reconnecting' | 'closed'>>({});
  const [clearCounters, setClearCounters] = useState<Record<string, number>>({});
  const [renamingId, setRenamingId] = useState<string>('');
  const [renameDraft, setRenameDraft] = useState<string>('');
  const [launching, setLaunching] = useState(false);

  const sessions = state.execs ?? [];
  const sshProfiles = state.settings.ssh_profiles ?? [];

  const activeSession = useMemo(
    () => sessions.find((s) => s.id === activeId) ?? null,
    [activeId, sessions],
  );

  useEffect(() => {
    if (activeId && sessions.some((s) => s.id === activeId)) return;
    if (sessions.length > 0) {
      const running = sessions.find((s) => s.status === 'running') ?? sessions[sessions.length - 1];
      setActiveId(running.id);
    } else if (activeId) {
      setActiveId('');
    }
  }, [activeId, sessions]);

  const handleStatusChange = useCallback(
    (id: string, status: 'connecting' | 'connected' | 'reconnecting' | 'closed') => {
      setWsStates((prev) => (prev[id] === status ? prev : { ...prev, [id]: status }));
    },
    [],
  );

  async function launchSession(target: 'local' | 'ssh', profile = '') {
    if (launching) return;
    setLaunching(true);
    try {
      const res = await apiRequest<{ session: ExecSession }>('/api/sessions/start', {
        target,
        profile,
        cols: 120,
        rows: 36,
      });
      setActiveId(res.session.id);
      onNotify(
        target === 'ssh' ? `Opened SSH tab (${profile})` : 'Opened local shell tab',
        'ok',
      );
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to start terminal', 'error');
    } finally {
      setLaunching(false);
    }
  }

  async function sendSignal(sig: string) {
    if (!activeSession) return;
    try {
      await apiRequest('/api/sessions/signal', { id: activeSession.id, signal: sig });
      onNotify(`Sent ${sig}`, 'info');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Signal failed', 'error');
    }
  }

  async function killSession(id: string) {
    try {
      await apiRequest('/api/sessions/kill', { id });
      onNotify('Terminal stopped', 'info');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Stop failed', 'error');
    }
  }

  async function removeTab(id: string) {
    try {
      await apiRequest('/api/sessions/remove', { id });
      if (activeId === id) {
        const remaining = sessions.filter((s) => s.id !== id);
        setActiveId(remaining[remaining.length - 1]?.id ?? '');
      }
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Close tab failed', 'error');
    }
  }

  async function respawnSession(id: string) {
    try {
      const res = await apiRequest<{ session: ExecSession }>('/api/sessions/respawn', { id });
      setActiveId(res.session.id);
      onNotify('Started fresh session tab', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Respawn failed', 'error');
    }
  }

  async function saveRename(id: string) {
    const trimmed = renameDraft.trim();
    setRenamingId('');
    if (!trimmed) return;
    try {
      await apiRequest('/api/sessions/rename', { id, name: trimmed });
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Rename failed', 'error');
    }
  }

  function tabLabel(s: ExecSession): string {
    if (s.name) return s.name;
    if (s.profile) return `ssh:${s.profile}`;
    if (s.kind === 'ssh' && s.host) return s.host;
    return `local · ${s.id.slice(-4)}`;
  }

  const activeWsStatus = activeSession ? (wsStates[activeSession.id] ?? 'connecting') : 'closed';

  return (
    <div className="flex h-full w-full flex-col overflow-hidden" style={{ backgroundColor: '#090b10' }}>
      {/* Top Tab Bar + Quick Launchers */}
      <div
        className="flex shrink-0 items-center justify-between gap-2 border-b px-3 py-1.5"
        style={{ backgroundColor: 'var(--bg-sidebar)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto">
          {sessions.map((s) => {
            const isActive = s.id === activeId;
            const running = s.status === 'running';
            return (
              <div
                key={s.id}
                onClick={() => setActiveId(s.id)}
                onDoubleClick={() => {
                  setRenamingId(s.id);
                  setRenameDraft(s.name || tabLabel(s));
                }}
                className="group flex shrink-0 items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs transition cursor-pointer"
                style={{
                  backgroundColor: isActive ? '#090b10' : 'var(--bg-elevated)',
                  borderColor: isActive ? 'var(--accent)' : 'var(--border-subtle)',
                  color: isActive ? '#eef2f8' : 'var(--text-secondary)',
                }}
              >
                <span
                  className={`h-2 w-2 shrink-0 rounded-full ${
                    running ? 'bg-emerald-400' : 'bg-slate-500'
                  }`}
                />
                {s.kind === 'ssh' ? (
                  <Server className="h-3 w-3 shrink-0 text-amber-400" />
                ) : (
                  <TermIcon className="h-3 w-3 shrink-0 text-sky-400" />
                )}

                {renamingId === s.id ? (
                  <input
                    autoFocus
                    value={renameDraft}
                    onClick={(e) => e.stopPropagation()}
                    onChange={(e) => setRenameDraft(e.target.value)}
                    onBlur={() => void saveRename(s.id)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') void saveRename(s.id);
                      if (e.key === 'Escape') setRenamingId('');
                    }}
                    className="w-28 rounded border bg-slate-900 px-1 py-0.5 font-mono-code text-xs text-white"
                    style={{ borderColor: 'var(--accent)' }}
                  />
                ) : (
                  <span className="max-w-[160px] truncate font-mono-code font-medium">{tabLabel(s)}</span>
                )}

                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    void removeTab(s.id);
                  }}
                  className="ml-0.5 rounded p-0.5 opacity-60 hover:bg-red-500/20 hover:text-red-400 hover:opacity-100 cursor-pointer"
                  title="Close tab"
                  aria-label={`Close ${tabLabel(s)}`}
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            );
          })}

          <button
            type="button"
            disabled={launching}
            onClick={() => void launchSession('local')}
            className="flex shrink-0 items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition hover:opacity-90 disabled:opacity-40 cursor-pointer"
            style={{ backgroundColor: 'var(--accent-strong)', borderColor: 'var(--accent)', color: '#fff' }}
            title="New local PTY shell tab"
          >
            <Plus className="h-3.5 w-3.5" /> Local
          </button>
        </div>

        {sshProfiles.length > 0 && (
          <div className="flex shrink-0 items-center gap-1.5">
            <select
              value={selectedProfile}
              onChange={(e) => setSelectedProfile(e.target.value)}
              className="rounded-lg border px-2 py-1.5 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">SSH Profile...</option>
              {sshProfiles.map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name} ({p.user || 'root'}@{p.host})
                </option>
              ))}
            </select>
            <button
              type="button"
              disabled={!selectedProfile || launching}
              onClick={() => {
                if (selectedProfile) void launchSession('ssh', selectedProfile);
              }}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium hover:opacity-90 disabled:opacity-40 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
            >
              <Server className="h-3.5 w-3.5 text-amber-400" /> Connect
            </button>
          </div>
        )}
      </div>

      {/* Active Session Status & Action Strip */}
      {activeSession && (
        <div
          className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 text-[11px]"
          style={{ backgroundColor: '#0e121b', borderColor: '#1e2536', color: '#98a4bc' }}
        >
          <div className="flex flex-wrap items-center gap-2 font-mono-code">
            <span
              className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${
                activeWsStatus === 'connected'
                  ? 'bg-emerald-500/20 text-emerald-300'
                  : activeWsStatus === 'reconnecting'
                    ? 'bg-amber-500/20 text-amber-300'
                    : 'bg-slate-600/30 text-slate-300'
              }`}
            >
              {activeWsStatus}
            </span>
            <span className="text-slate-200">{activeSession.command}</span>
            {activeSession.cwd && <span className="hidden truncate text-slate-400 sm:inline">{activeSession.cwd}</span>}
            {activeSession.cols && activeSession.rows && (
              <span className="text-slate-500">
                {activeSession.cols}×{activeSession.rows}
              </span>
            )}
            {activeSession.exit_code != null && (
              <span className="text-amber-300">exit {activeSession.exit_code}</span>
            )}
          </div>

          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => {
                setRenamingId(activeSession.id);
                setRenameDraft(activeSession.name || tabLabel(activeSession));
              }}
              className="flex items-center gap-1 rounded border border-slate-700/80 bg-slate-800/60 px-2 py-0.5 text-slate-200 hover:bg-slate-700/60 cursor-pointer"
              title="Rename tab"
            >
              <Pencil className="h-3 w-3" /> Rename
            </button>
            <button
              type="button"
              onClick={() => void sendSignal('SIGINT')}
              disabled={activeSession.status !== 'running'}
              className="rounded border border-slate-700/80 bg-slate-800/60 px-2 py-0.5 font-mono-code text-slate-200 hover:bg-slate-700/60 disabled:opacity-40 cursor-pointer"
            >
              Ctrl+C
            </button>
            <button
              type="button"
              onClick={() => void sendSignal('EOF')}
              disabled={activeSession.status !== 'running'}
              className="rounded border border-slate-700/80 bg-slate-800/60 px-2 py-0.5 font-mono-code text-slate-200 hover:bg-slate-700/60 disabled:opacity-40 cursor-pointer"
            >
              Ctrl+D
            </button>
            <button
              type="button"
              onClick={() =>
                setClearCounters((prev) => ({
                  ...prev,
                  [activeSession.id]: (prev[activeSession.id] ?? 0) + 1,
                }))
              }
              className="flex items-center gap-1 rounded border border-slate-700/80 bg-slate-800/60 px-2 py-0.5 text-slate-200 hover:bg-slate-700/60 cursor-pointer"
              title="Clear terminal viewport"
            >
              <Eraser className="h-3 w-3" /> Clear
            </button>

            <div className="mx-0.5 flex items-center rounded border border-slate-700/80 bg-slate-800/60">
              <button
                type="button"
                onClick={() => setFontSize((f) => Math.max(10, f - 1))}
                className="px-1.5 py-0.5 text-slate-300 hover:text-white cursor-pointer"
                aria-label="Decrease font size"
              >
                <Minus className="h-3 w-3" />
              </button>
              <span className="px-1 font-mono-code text-[10px] tabular-nums">{fontSize}px</span>
              <button
                type="button"
                onClick={() => setFontSize((f) => Math.min(22, f + 1))}
                className="px-1.5 py-0.5 text-slate-300 hover:text-white cursor-pointer"
                aria-label="Increase font size"
              >
                <Plus className="h-3 w-3" />
              </button>
            </div>

            {activeSession.status === 'running' ? (
              <button
                type="button"
                onClick={() => void killSession(activeSession.id)}
                className="flex items-center gap-1 rounded border border-red-500/40 bg-red-500/15 px-2 py-0.5 text-red-300 hover:bg-red-500/25 cursor-pointer"
              >
                <Square className="h-3 w-3" /> Stop
              </button>
            ) : (
              <button
                type="button"
                onClick={() => void respawnSession(activeSession.id)}
                className="flex items-center gap-1 rounded border border-emerald-500/40 bg-emerald-500/15 px-2 py-0.5 text-emerald-300 hover:bg-emerald-500/25 cursor-pointer"
              >
                <RotateCcw className="h-3 w-3" /> Respawn
              </button>
            )}
          </div>
        </div>
      )}

      {/* Full-Height Mounted Terminal Area */}
      <div className="relative min-h-0 flex-1 overflow-hidden">
        {sessions.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center p-8 text-center">
            <div className="mb-3 flex h-12 w-12 items-center justify-center rounded-2xl bg-sky-500/15 text-sky-400">
              <TermIcon className="h-6 w-6" />
            </div>
            <h2 className="text-base font-semibold text-slate-100">Interactive Terminal</h2>
            <p className="mt-1 max-w-md text-xs text-slate-400">
              Open a local PTY shell or connect directly to any configured SSH profile. Each tab stays live in the
              background with full xterm-256color emulation.
            </p>
            <div className="mt-5 flex flex-wrap justify-center gap-2">
              <button
                type="button"
                disabled={launching}
                onClick={() => void launchSession('local')}
                className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
              >
                <Plus className="h-4 w-4" /> Open Local Shell
              </button>
              {sshProfiles.slice(0, 4).map((p) => (
                <button
                  key={p.name}
                  type="button"
                  disabled={launching}
                  onClick={() => void launchSession('ssh', p.name)}
                  className="flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-800/80 px-3.5 py-2 font-mono-code text-xs text-slate-200 hover:border-amber-400/60 cursor-pointer"
                >
                  <Server className="h-3.5 w-3.5 text-amber-400" /> {p.name}
                </button>
              ))}
            </div>
          </div>
        ) : (
          sessions.map((s) => (
            <TerminalPane
              key={s.id}
              session={s}
              active={s.id === activeId}
              isViewVisible={isVisible}
              fontSize={fontSize}
              clearTrigger={clearCounters[s.id] ?? 0}
              onStatusChange={handleStatusChange}
            />
          ))
        )}
      </div>
    </div>
  );
}
