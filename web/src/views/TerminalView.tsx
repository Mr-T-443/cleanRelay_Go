import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ChevronDown,
  ChevronRight,
  Folder,
  History,
  Lock,
  Play,
  Plug,
  RefreshCw,
  RotateCcw,
  Search,
  ShieldAlert,
  Square,
  Terminal as TermIcon,
  Unlock,
  Users,
} from 'lucide-react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';
import { apiRequest, getAdminSecret } from '../lib/api';
import type { DashboardState, ExecSession, TerminalChunkHit, TerminalSessionRecord } from '../types/api';

interface TerminalViewProps {
  state: DashboardState;
  isVisible: boolean;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

export function TerminalView({ state, isVisible, onNotify }: TerminalViewProps) {
  const [attachedId, setAttachedId] = useState<string>('');
  const [selectedProfile, setSelectedProfile] = useState<string>('');
  const [sessionName, setSessionName] = useState<string>('');
  const [wsStatus, setWsStatus] = useState<'idle' | 'connected' | 'reconnecting' | 'closed'>('idle');
  const [clientsOpen, setClientsOpen] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [histQuery, setHistQuery] = useState('');
  const [histSessions, setHistSessions] = useState<TerminalSessionRecord[]>([]);
  const [histHits, setHistHits] = useState<TerminalChunkHit[]>([]);
  const [histLoading, setHistLoading] = useState(false);

  const termHostRef = useRef<HTMLDivElement | null>(null);
  const fitRef = useRef<(() => void) | null>(null);
  const sessionStatusRef = useRef<string>('running');

  const activeSession = useMemo(
    () => state.execs.find((s) => s.id === attachedId) ?? null,
    [attachedId, state.execs],
  );

  useEffect(() => {
    sessionStatusRef.current = activeSession?.status ?? 'running';
  }, [activeSession?.status]);

  // Auto-select first running session if none attached
  useEffect(() => {
    if (attachedId && state.execs.some((s) => s.id === attachedId)) return;
    if (!attachedId && state.execs.length > 0) {
      const running = state.execs.find((s) => s.status === 'running') ?? state.execs[0];
      setAttachedId(running.id);
    }
  }, [attachedId, state.execs]);

  // Re-fit xterm when switching back to MCP Terminal tab
  useEffect(() => {
    if (!isVisible) return;
    const raf = requestAnimationFrame(() => {
      fitRef.current?.();
    });
    return () => cancelAnimationFrame(raf);
  }, [isVisible]);

  useEffect(() => {
    const el = termHostRef.current;
    if (!el || !attachedId) {
      setWsStatus('idle');
      return;
    }

    const term = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      lineHeight: 1.15,
      scrollback: 5000,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      theme: {
        background: '#090b10',
        foreground: '#e2e8f0',
        cursor: '#38bdf8',
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);

    let ws: WebSocket | null = null;
    let disposed = false;
    let attempts = 0;
    let reconnectTimer: number | null = null;
    let hasConnectedOnce = false;

    const syncSize = () => {
      if (disposed || el.clientWidth < 40 || el.clientHeight < 40) return;
      try {
        fit.fit();
        term.refresh(0, Math.max(0, term.rows - 1));
        if (ws && ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
        }
      } catch {
        // Ignore transient hidden container geometry
      }
    };
    fitRef.current = syncSize;

    const connect = () => {
      if (disposed) return;
      const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
      const wsUrl = `${proto}//${window.location.host}/api/ws/terminal?admin=${encodeURIComponent(getAdminSecret())}&id=${encodeURIComponent(attachedId)}`;
      const sock = new WebSocket(wsUrl);
      sock.binaryType = 'arraybuffer';
      ws = sock;

      sock.onopen = () => {
        if (disposed) return;
        attempts = 0;
        setWsStatus('connected');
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
          setWsStatus('reconnecting');
          reconnectTimer = window.setTimeout(connect, delay);
          return;
        }
        setWsStatus('closed');
        term.write('\r\n\x1b[90m[session disconnected]\x1b[0m\r\n');
      };
    };

    connect();

    const onData = term.onData((data) => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'input', data }));
      }
    });

    let rafId = 0;
    const ro = new ResizeObserver(() => {
      cancelAnimationFrame(rafId);
      rafId = requestAnimationFrame(syncSize);
    });
    ro.observe(el);
    rafId = requestAnimationFrame(syncSize);
    void document.fonts?.ready.then(() => {
      if (!disposed) {
        term.clearTextureAtlas();
        syncSize();
      }
    });

    return () => {
      disposed = true;
      fitRef.current = null;
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
      cancelAnimationFrame(rafId);
      ro.disconnect();
      onData.dispose();
      if (ws) ws.close();
      term.dispose();
    };
  }, [attachedId]);

  const loadTermHistory = useCallback(
    async (q = histQuery) => {
      setHistLoading(true);
      try {
        const qs = new URLSearchParams({ limit: '50' });
        if (q.trim()) qs.set('q', q.trim());
        const res = await apiRequest<{ sessions: TerminalSessionRecord[]; hits: TerminalChunkHit[] }>(
          `/api/sessions/history?${qs.toString()}`,
        );
        setHistSessions(res.sessions ?? []);
        setHistHits(res.hits ?? []);
      } catch (err) {
        onNotify(err instanceof Error ? err.message : 'Failed to load terminal history', 'error');
      } finally {
        setHistLoading(false);
      }
    },
    [histQuery, onNotify],
  );

  useEffect(() => {
    if (historyOpen) {
      void loadTermHistory();
    }
  }, [historyOpen, loadTermHistory]);

  async function launchSession(target: 'local' | 'ssh') {
    try {
      const res = await apiRequest<{ session: ExecSession }>('/api/sessions/start', {
        target,
        profile: target === 'ssh' ? selectedProfile : '',
        name: sessionName.trim(),
        cols: 110,
        rows: 32,
      });
      setSessionName('');
      setAttachedId(res.session.id);
      onNotify(`Started ${res.session.kind} session ${res.session.name || res.session.id}`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to start terminal', 'error');
    }
  }

  async function toggleHumanLock(s: ExecSession) {
    try {
      const nextLocked = !s.human_locked;
      await apiRequest('/api/sessions/lock', { id: s.id, locked: nextLocked });
      onNotify(
        nextLocked
          ? `Took control of ${s.name || s.id} (AI input paused)`
          : `Handed ${s.name || s.id} back to shared AI control`,
        'ok',
      );
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Lock toggle failed', 'error');
    }
  }

  async function respawnSession(id: string) {
    try {
      const res = await apiRequest<{ session: ExecSession }>('/api/sessions/respawn', { id });
      setAttachedId(res.session.id);
      onNotify(`Respawned session as ${res.session.name || res.session.id}`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Respawn failed', 'error');
    }
  }

  async function killSession(id: string) {
    try {
      await apiRequest('/api/sessions/kill', { id });
      onNotify(`Stopped session ${id}`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Kill failed', 'error');
    }
  }

  async function sendSignal(id: string, signal: string) {
    try {
      await apiRequest('/api/sessions/signal', { id, signal });
      onNotify(`Sent ${signal} to ${id}`, 'info');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Signal failed', 'error');
    }
  }

  async function killAllElevated() {
    try {
      const res = await apiRequest<{ stopped: number }>('/api/sessions/kill-elevated', {});
      onNotify(`Stopped ${res.stopped} elevated session(s)`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Kill elevated failed', 'error');
    }
  }

  const runningCount = state.execs.filter((s) => s.status === 'running').length;

  return (
    <div className="space-y-4">
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <TermIcon className="h-4 w-4 text-sky-400" />
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              MCP Collaborative Terminal ({runningCount} active / {state.execs.length} total)
            </h2>
            {wsStatus === 'connected' && (
              <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-semibold text-emerald-400">
                WS Live
              </span>
            )}
            {wsStatus === 'reconnecting' && (
              <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold text-amber-300">
                Reconnecting...
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <input
              value={sessionName}
              onChange={(e) => setSessionName(e.target.value)}
              placeholder="Optional label..."
              className="w-32 rounded-lg border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
            <button
              type="button"
              onClick={() => void launchSession('local')}
              className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
            >
              <Play className="h-3.5 w-3.5" /> Local Shell
            </button>
            {(state.settings.ssh_profiles?.length ?? 0) > 0 && (
              <>
                <select
                  value={selectedProfile}
                  onChange={(e) => setSelectedProfile(e.target.value)}
                  className="rounded-lg border px-2.5 py-1.5 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                >
                  <option value="">SSH Profile...</option>
                  {(state.settings.ssh_profiles ?? []).map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.name} ({p.user}@{p.host})
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={!selectedProfile}
                  onClick={() => void launchSession('ssh')}
                  className="rounded-lg border px-3 py-1.5 text-xs font-semibold disabled:opacity-40 hover:opacity-85 cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
                >
                  Open SSH
                </button>
              </>
            )}
            <button
              type="button"
              onClick={() => setHistoryOpen((v) => !v)}
              className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer"
              style={{
                backgroundColor: historyOpen ? 'rgba(56,189,248,0.14)' : 'var(--bg-elevated)',
                borderColor: historyOpen ? 'var(--accent)' : 'var(--border-subtle)',
              }}
            >
              <History className="h-3.5 w-3.5" /> History & Recovery
            </button>
            {state.execs.some((s) => s.elevated && s.status === 'running') && (
              <button
                type="button"
                onClick={() => void killAllElevated()}
                className="flex items-center gap-1.5 rounded-lg border border-amber-500/50 bg-amber-500/15 px-3 py-1.5 text-xs font-semibold text-amber-300 hover:bg-amber-500/25 cursor-pointer"
              >
                <ShieldAlert className="h-3.5 w-3.5" /> Kill Elevated
              </button>
            )}
          </div>
        </div>

        {/* Multi-session Tab Bar */}
        <div className="mb-3 flex flex-wrap items-center gap-1.5">
          {state.execs.length === 0 ? (
            <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
              No active or recent PTY/SSH sessions. Start a local/SSH shell or attach to any AI-launched session.
            </div>
          ) : (
            state.execs.map((s) => {
              const selected = attachedId === s.id;
              const isRunning = s.status === 'running';
              const ownerLabel = s.human_locked ? 'USER' : (s.owner || 'shared').toUpperCase();
              const ownerStyle = s.human_locked
                ? 'bg-amber-500/20 text-amber-300'
                : s.owner === 'ai'
                  ? 'bg-violet-500/20 text-violet-300'
                  : 'bg-sky-500/15 text-sky-300';

              return (
                <button
                  key={s.id}
                  type="button"
                  onClick={() => setAttachedId(s.id)}
                  className="flex items-center gap-2 rounded-lg border px-2.5 py-1.5 text-left text-xs transition cursor-pointer"
                  style={{
                    backgroundColor: selected ? 'rgba(56,189,248,0.14)' : 'var(--bg-elevated)',
                    borderColor: selected ? 'var(--accent)' : 'var(--border-subtle)',
                  }}
                >
                  <span
                    className={`h-2 w-2 rounded-full ${
                      isRunning ? 'bg-emerald-400' : s.status === 'exited' ? 'bg-slate-400' : 'bg-red-400'
                    }`}
                  />
                  <span className="font-mono-code font-semibold">
                    {s.name ? `${s.name} (${s.id})` : s.id}
                  </span>
                  {s.profile && (
                    <span className="rounded bg-amber-500/15 px-1 py-0.5 font-mono-code text-[10px] text-amber-300">
                      @{s.profile}
                    </span>
                  )}
                  <span className={`rounded px-1 py-0.5 text-[10px] font-bold ${ownerStyle}`}>
                    {ownerLabel}
                  </span>
                  {s.last_ai_at && isRunning && (
                    <span className="font-mono-code text-[10px] text-violet-300" title={`Last AI activity at ${s.last_ai_at}`}>
                      AI {s.last_ai_at}
                    </span>
                  )}
                </button>
              );
            })
          )}
        </div>

        {/* Active Session Toolbar & Human Lock Banner */}
        {activeSession && (
          <div
            className="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <span className="font-mono-code font-bold uppercase text-sky-400">{activeSession.kind}</span>
              <span className="font-mono-code font-semibold">{activeSession.command}</span>
              {activeSession.cwd && (
                <span className="inline-flex items-center gap-1 font-mono-code text-[11px]" style={{ color: 'var(--text-secondary)' }}>
                  <Folder className="h-3 w-3 text-amber-400" /> {activeSession.cwd}
                </span>
              )}
              {activeSession.title && (
                <span className="truncate text-[11px]" style={{ color: 'var(--text-muted)' }}>
                  — {activeSession.title}
                </span>
              )}
              {activeSession.alt_screen && (
                <span className="rounded bg-purple-500/20 px-1.5 py-0.5 text-[10px] font-bold text-purple-300">
                  TUI
                </span>
              )}
              {activeSession.exit_code !== undefined && (
                <span className="rounded bg-slate-500/20 px-1.5 py-0.5 font-mono-code text-[10px]">
                  exit={activeSession.exit_code}
                </span>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {activeSession.status === 'running' ? (
                <>
                  <button
                    type="button"
                    onClick={() => void toggleHumanLock(activeSession)}
                    className={`flex items-center gap-1 rounded border px-2.5 py-1 text-xs font-semibold cursor-pointer ${
                      activeSession.human_locked
                        ? 'border-amber-500/60 bg-amber-500/20 text-amber-200'
                        : 'border-sky-500/40 bg-sky-500/10 text-sky-300'
                    }`}
                  >
                    {activeSession.human_locked ? (
                      <>
                        <Unlock className="h-3 w-3" /> Hand Back to AI
                      </>
                    ) : (
                      <>
                        <Lock className="h-3 w-3" /> Take Over
                      </>
                    )}
                  </button>
                  <button
                    type="button"
                    onClick={() => void sendSignal(activeSession.id, 'SIGINT')}
                    className="rounded border px-2 py-1 font-mono-code text-[11px] hover:opacity-85 cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                    title="Send Ctrl+C (SIGINT)"
                  >
                    ^C
                  </button>
                  <button
                    type="button"
                    onClick={() => void sendSignal(activeSession.id, 'EOF')}
                    className="rounded border px-2 py-1 font-mono-code text-[11px] hover:opacity-85 cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                    title="Send Ctrl+D (EOF)"
                  >
                    ^D
                  </button>
                  <button
                    type="button"
                    onClick={() => void killSession(activeSession.id)}
                    className="flex items-center gap-1 rounded bg-red-600/85 px-2.5 py-1 text-xs font-medium text-white hover:bg-red-500 cursor-pointer"
                  >
                    <Square className="h-3 w-3" /> Kill
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  onClick={() => void respawnSession(activeSession.id)}
                  className="flex items-center gap-1 rounded bg-emerald-600 px-2.5 py-1 text-xs font-semibold text-white hover:bg-emerald-500 cursor-pointer"
                >
                  <RotateCcw className="h-3 w-3" /> Respawn
                </button>
              )}
              <button
                type="button"
                onClick={() => setAttachedId('')}
                className="flex items-center gap-1 rounded border px-2 py-1 text-xs cursor-pointer"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                <Plug className="h-3 w-3" /> Detach
              </button>
            </div>
          </div>
        )}

        {activeSession?.human_locked && (
          <div className="mb-2.5 flex items-center justify-between rounded-lg border border-amber-500/50 bg-amber-500/12 px-3 py-2 text-xs text-amber-200">
            <span>
              <strong>Interactive Human Lock active:</strong> You have exclusive keyboard control. AI calls to send/signal/kill return <code className="font-mono-code">ERR_USER_CONTROL</code> (read-only observation remains allowed).
            </span>
            <button
              type="button"
              onClick={() => void toggleHumanLock(activeSession)}
              className="ml-3 shrink-0 rounded bg-amber-500/25 px-2.5 py-1 font-semibold hover:bg-amber-500/35 cursor-pointer"
            >
              Hand Back
            </button>
          </div>
        )}

        <div
          className="overflow-hidden rounded-xl border p-3"
          style={{ backgroundColor: '#090b10', borderColor: 'var(--border-subtle)' }}
        >
          {attachedId ? (
            <div ref={termHostRef} className="relative h-[480px] w-full overflow-hidden" />
          ) : (
            <div className="flex h-52 items-center justify-center text-xs" style={{ color: 'var(--text-muted)' }}>
              Launch a shell or pick an active session tab above to attach the live WebSocket terminal.
            </div>
          )}
        </div>
      </section>

      {/* Persisted Terminal History & Recovery Drawer */}
      {historyOpen && (
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Terminal Transcript History (FTS5) & Session Recovery
            </h3>
            <div className="flex items-center gap-2">
              <div className="relative">
                <Search
                  className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2"
                  style={{ color: 'var(--text-muted)' }}
                />
                <input
                  value={histQuery}
                  onChange={(e) => setHistQuery(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') void loadTermHistory();
                  }}
                  placeholder="Search terminal transcripts..."
                  className="w-64 rounded-lg border py-1.5 pr-3 pl-8 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                />
              </div>
              <button
                type="button"
                onClick={() => void loadTermHistory()}
                disabled={histLoading}
                className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
              >
                <RefreshCw className={`h-3.5 w-3.5 ${histLoading ? 'animate-spin' : ''}`} /> Search
              </button>
            </div>
          </div>

          {histHits.length > 0 && (
            <div className="mb-3 space-y-1.5">
              <div className="text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                Transcript Matches ({histHits.length})
              </div>
              {histHits.slice(0, 20).map((h, idx) => (
                <div
                  key={`${h.session_id}-${idx}`}
                  className="rounded-lg border p-2 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="mb-1 flex items-center justify-between font-mono-code text-[11px]">
                    <span className="font-semibold text-sky-400">
                      {h.name ? `${h.name} (${h.session_id})` : h.session_id} {h.profile ? `@${h.profile}` : ''}
                    </span>
                    <span style={{ color: 'var(--text-muted)' }}>{new Date(h.timestamp).toLocaleString()}</span>
                  </div>
                  <div className="font-mono-code text-[11px] whitespace-pre-wrap" style={{ color: 'var(--text-secondary)' }}>
                    {h.snippet}
                  </div>
                </div>
              ))}
            </div>
          )}

          {histSessions.length === 0 ? (
            <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
              No persisted terminal sessions recorded yet.
            </div>
          ) : (
            <div className="max-h-64 space-y-1.5 overflow-y-auto">
              {histSessions.map((hs) => (
                <div
                  key={hs.id}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex min-w-0 flex-wrap items-center gap-2 font-mono-code">
                    <span className="font-semibold text-sky-400">{hs.name || hs.id}</span>
                    <span className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
                      {hs.kind}
                      {hs.profile ? ` @${hs.profile}` : ''}
                    </span>
                    <span className="truncate" style={{ color: 'var(--text-secondary)' }}>
                      {hs.command}
                    </span>
                    {hs.cwd && (
                      <span className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
                        in {hs.cwd}
                      </span>
                    )}
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                      {hs.status}
                      {hs.exit_code !== undefined ? ` (${hs.exit_code})` : ''}
                    </span>
                    <button
                      type="button"
                      onClick={() => void respawnSession(hs.id)}
                      className="flex items-center gap-1 rounded border px-2 py-1 text-[11px] font-semibold hover:opacity-85 cursor-pointer"
                      style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                    >
                      <RotateCcw className="h-3 w-3" /> Respawn
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      )}

      {/* Collapsible Connected MCP Clients Section */}
      <section
        className="rounded-xl border"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <button
          type="button"
          onClick={() => setClientsOpen((v) => !v)}
          className="flex w-full items-center justify-between px-4 py-3 text-left text-xs font-semibold uppercase tracking-wider cursor-pointer"
          style={{ color: 'var(--text-secondary)' }}
        >
          <span className="flex items-center gap-2">
            {clientsOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
            <Users className="h-3.5 w-3.5 text-sky-400" />
            Connected MCP Clients ({state.clients.length})
          </span>
          <span className="font-mono-code text-[11px] font-normal" style={{ color: 'var(--text-muted)' }}>
            {state.sessions} active session(s)
          </span>
        </button>

        {clientsOpen && (
          <div className="border-t px-4 py-3" style={{ borderColor: 'var(--border-subtle)' }}>
            {state.clients.length === 0 ? (
              <div className="text-sm" style={{ color: 'var(--text-muted)' }}>
                No MCP clients have connected yet.
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-xs">
                  <thead>
                    <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                      <th className="py-2 pr-3">Client</th>
                      <th className="py-2 pr-3">Protocol</th>
                      <th className="py-2 pr-3">Transport</th>
                      <th className="py-2 pr-3">Remote</th>
                      <th className="py-2 pr-3 text-right">Requests</th>
                      <th className="py-2 text-right">Last Seen</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
                    {state.clients.map((c) => (
                      <tr key={c.id}>
                        <td className="py-2 pr-3 font-medium">
                          {c.name || 'mcp-client'}{' '}
                          {c.version && <span style={{ color: 'var(--text-muted)' }}>v{c.version}</span>}
                        </td>
                        <td className="py-2 pr-3 font-mono-code">{c.protocol || '—'}</td>
                        <td className="py-2 pr-3 font-mono-code">{c.transport}</td>
                        <td className="py-2 pr-3 font-mono-code">{c.remote}</td>
                        <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{c.requests}</td>
                        <td className="py-2 text-right font-mono-code tabular-nums" style={{ color: 'var(--text-muted)' }}>
                          {new Date(c.last_seen).toLocaleTimeString()}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        )}
      </section>
    </div>
  );
}
