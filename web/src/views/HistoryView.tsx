import { useCallback, useEffect, useRef, useState } from 'react';
import { Copy, Database, Download, MessageSquare, RefreshCw, Search, ShieldAlert, Terminal, X } from 'lucide-react';
import { apiRequest, formatBytes, getAdminSecret, prettyJSON } from '../lib/api';
import type {
  DashboardState,
  HistoryEntryRecord,
  HistoryEntrySummary,
  HistoryInboxRecord,
  HistorySession,
  HistoryTerminalChunk,
  HistoryTerminalHit,
  HistoryTerminalSession,
} from '../types/api';

interface HistoryViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
}

type HistorySection = 'calls' | 'terminals' | 'inbox';

export function HistoryView({ state, onNotify }: HistoryViewProps) {
  const [section, setSection] = useState<HistorySection>('calls');
  const [query, setQuery] = useState('');
  const [toolFilter, setToolFilter] = useState('');
  const [targetFilter, setTargetFilter] = useState('');
  const [sessionFilter, setSessionFilter] = useState('');
  const [errorsOnly, setErrorsOnly] = useState(false);
  const [sessions, setSessions] = useState<HistorySession[]>([]);
  const [entries, setEntries] = useState<HistoryEntrySummary[]>([]);
  const [selected, setSelected] = useState<HistoryEntryRecord | null>(null);
  const [loading, setLoading] = useState(false);
  const [newEntriesCount, setNewEntriesCount] = useState(0);

  const [termQuery, setTermQuery] = useState('');
  const [termSessions, setTermSessions] = useState<HistoryTerminalSession[]>([]);
  const [termHits, setTermHits] = useState<HistoryTerminalHit[]>([]);
  const [selectedTerm, setSelectedTerm] = useState<{
    session: HistoryTerminalSession;
    chunks: HistoryTerminalChunk[];
  } | null>(null);

  const [inboxQuery, setInboxQuery] = useState('');
  const [inboxStatus, setInboxStatus] = useState('');
  const [inboxItems, setInboxItems] = useState<HistoryInboxRecord[]>([]);

  const liveTotalRef = useRef<number>(state.history_stats?.total_entries ?? 0);
  const lastLoadedTotalRef = useRef<number>(state.history_stats?.total_entries ?? 0);
  liveTotalRef.current = state.history_stats?.total_entries ?? 0;

  const loadHistory = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({
        limit: '100',
        session_id: sessionFilter,
        tool: toolFilter,
        target: targetFilter,
        errors_only: errorsOnly ? '1' : '0',
      });
      if (query.trim()) {
        qs.set('q', query.trim());
      }
      const endpoint = query.trim() ? `/api/history/search?${qs.toString()}` : `/api/history/recent?${qs.toString()}`;
      const [sessRes, entryRes] = await Promise.all([
        apiRequest<{ sessions: HistorySession[] }>('/api/history/sessions?limit=50'),
        apiRequest<{ entries: HistoryEntrySummary[] }>(endpoint),
      ]);
      setSessions(sessRes.sessions ?? []);
      setEntries(entryRes.entries ?? []);
      lastLoadedTotalRef.current = liveTotalRef.current;
      setNewEntriesCount(0);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load history', 'error');
    } finally {
      setLoading(false);
    }
  }, [errorsOnly, onNotify, query, sessionFilter, targetFilter, toolFilter]);

  const loadTerminalHistory = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({ limit: '50' });
      if (termQuery.trim()) qs.set('q', termQuery.trim());
      const res = await apiRequest<{ sessions: HistoryTerminalSession[]; hits: HistoryTerminalHit[] }>(
        `/api/sessions/history?${qs.toString()}`,
      );
      setTermSessions(res.sessions ?? []);
      setTermHits(res.hits ?? []);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load terminal history', 'error');
    } finally {
      setLoading(false);
    }
  }, [onNotify, termQuery]);

  const loadInboxHistory = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({ limit: '100' });
      if (inboxStatus) qs.set('status', inboxStatus);
      if (inboxQuery.trim()) qs.set('q', inboxQuery.trim());
      const res = await apiRequest<{ messages: HistoryInboxRecord[] }>(`/api/history/inbox?${qs.toString()}`);
      setInboxItems(res.messages ?? []);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load guidance history', 'error');
    } finally {
      setLoading(false);
    }
  }, [inboxQuery, inboxStatus, onNotify]);

  useEffect(() => {
    if (section === 'calls') void loadHistory();
    else if (section === 'terminals') void loadTerminalHistory();
    else void loadInboxHistory();
  }, [loadHistory, loadInboxHistory, loadTerminalHistory, section]);

  useEffect(() => {
    const liveTotal = state.history_stats?.total_entries ?? 0;
    if (liveTotal > lastLoadedTotalRef.current) {
      const delta = liveTotal - lastLoadedTotalRef.current;
      if (section === 'calls' && !query.trim() && !selected) {
        void loadHistory();
      } else {
        setNewEntriesCount(delta);
      }
    }
  }, [loadHistory, query, section, selected, state.history_stats?.total_entries]);

  async function inspectEntry(id: number) {
    try {
      const res = await apiRequest<{ entry: HistoryEntryRecord }>(`/api/history/entry/${id}`);
      setSelected(res.entry);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load entry', 'error');
    }
  }

  async function inspectTerminal(id: string) {
    try {
      const res = await apiRequest<{ session: HistoryTerminalSession; chunks: HistoryTerminalChunk[] }>(
        `/api/sessions/history/${encodeURIComponent(id)}?limit=200`,
      );
      setSelectedTerm({ session: res.session, chunks: res.chunks ?? [] });
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to load transcript', 'error');
    }
  }

  async function exportHistoryJSONL() {
    try {
      const qs = new URLSearchParams({
        limit: '2000',
        session_id: sessionFilter,
        tool: toolFilter,
        target: targetFilter,
        errors_only: errorsOnly ? '1' : '0',
      });
      const res = await fetch(`/api/history/export?${qs.toString()}`, {
        headers: { 'X-Web2Pc-Admin': getAdminSecret() },
      });
      if (!res.ok) throw new Error(`Export failed (${res.status})`);
      const text = await res.text();
      const blob = new Blob([text], { type: 'application/x-ndjson' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = `cleanrelay-history-${new Date().toISOString().slice(0, 19).replace(/:/g, '-')}.jsonl`;
      a.click();
      URL.revokeObjectURL(url);
      onNotify('Exported filtered history as JSONL', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Export failed', 'error');
    }
  }

  function copyText(label: string, text: string) {
    void navigator.clipboard.writeText(text).then(() => onNotify(`${label} copied`, 'ok'));
  }

  function refreshActive() {
    if (section === 'calls') void loadHistory();
    else if (section === 'terminals') void loadTerminalHistory();
    else void loadInboxHistory();
  }

  const hstats = state.history_stats;

  return (
    <div className="space-y-4">
      <section
        className="flex flex-wrap items-center justify-between gap-3 rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex items-center gap-2.5">
          <Database className="h-4 w-4 text-sky-400" />
          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Persistent Execution History (SQLite WAL + FTS5)
            </h2>
            <p className="mt-0.5 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
              {hstats?.enabled
                ? `${hstats.total_entries} calls · ${hstats.total_sessions} sessions · ${hstats.terminal_sessions ?? 0} terminals (${hstats.terminal_chunks ?? 0} chunks) · ${hstats.inbox_messages ?? 0} guidance · ${hstats.error_entries} errors · ${formatBytes(hstats.db_bytes)}`
                : 'History database is disabled in config.ini'}
            </p>
          </div>
          {(hstats?.write_errors ?? 0) > 0 && (
            <span className="rounded bg-amber-500/20 px-2 py-0.5 font-mono-code text-[10px] font-bold text-amber-300">
              {hstats?.write_errors} write err
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div className="flex rounded-lg border p-0.5 text-xs" style={{ borderColor: 'var(--border-subtle)' }}>
            {(
              [
                ['calls', 'Tool Calls', Database],
                ['terminals', 'Terminals', Terminal],
                ['inbox', 'Guidance / Acks', MessageSquare],
              ] as const
            ).map(([key, label, Icon]) => (
              <button
                key={key}
                type="button"
                onClick={() => setSection(key)}
                className="flex items-center gap-1 rounded-md px-2.5 py-1 font-medium cursor-pointer"
                style={{
                  backgroundColor: section === key ? 'rgba(56,189,248,0.18)' : 'transparent',
                  color: section === key ? 'var(--accent)' : 'var(--text-secondary)',
                }}
              >
                <Icon className="h-3.5 w-3.5" />
                {label}
              </button>
            ))}
          </div>

          {newEntriesCount > 0 && section === 'calls' && (
            <button
              type="button"
              onClick={() => void loadHistory()}
              className="rounded-lg bg-sky-500/20 px-2.5 py-1.5 text-xs font-semibold text-sky-300 hover:bg-sky-500/30 cursor-pointer"
            >
              +{newEntriesCount} new
            </button>
          )}
          {section === 'calls' && (
            <button
              type="button"
              onClick={() => void exportHistoryJSONL()}
              disabled={!hstats?.enabled}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-40 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
            >
              <Download className="h-3.5 w-3.5" />
              Export JSONL
            </button>
          )}
          <button
            type="button"
            onClick={refreshActive}
            disabled={loading}
            className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-50 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
            Refresh
          </button>
        </div>
      </section>

      {section === 'calls' && (
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center gap-2">
            <div className="relative min-w-[220px] flex-1">
              <Search
                className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2"
                style={{ color: 'var(--text-muted)' }}
              />
              <input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void loadHistory();
                }}
                placeholder="FTS5 full-text search across args, outputs, tools & targets..."
                className="w-full rounded-lg border py-1.5 pr-3 pl-8 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </div>

            <select
              value={toolFilter}
              onChange={(e) => setToolFilter(e.target.value)}
              className="rounded-lg border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">All Tools</option>
              {['batch', 'exec', 'manage', 'read', 'search', 'write'].map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </select>

            <select
              value={targetFilter}
              onChange={(e) => setTargetFilter(e.target.value)}
              className="rounded-lg border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">All Targets</option>
              <option value="local">local</option>
              <option value="multi">multi</option>
              {(state.settings.ssh_profiles ?? []).map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name}
                </option>
              ))}
            </select>

            <select
              value={sessionFilter}
              onChange={(e) => setSessionFilter(e.target.value)}
              className="max-w-[200px] rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">All Sessions ({sessions.length})</option>
              {sessions.map((s) => (
                <option key={s.session_id} value={s.session_id}>
                  {s.client_name || s.session_id.slice(0, 18)} ({s.call_count})
                </option>
              ))}
            </select>

            <label
              className="flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs cursor-pointer"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <input
                type="checkbox"
                checked={errorsOnly}
                onChange={(e) => setErrorsOnly(e.target.checked)}
                className="accent-red-500"
              />
              Errors / Blocked only
            </label>
          </div>

          <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
            <div className={selected ? 'lg:col-span-7' : 'lg:col-span-12'}>
              {entries.length === 0 ? (
                <div className="py-10 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
                  No matching history records found.
                </div>
              ) : (
                <div className="max-h-[540px] space-y-1.5 overflow-y-auto pr-1">
                  {entries.map((e) => (
                    <button
                      key={e.id}
                      type="button"
                      onClick={() => void inspectEntry(e.id)}
                      className="w-full rounded-lg border p-2.5 text-left text-xs transition hover:opacity-90 cursor-pointer"
                      style={{
                        backgroundColor: selected?.id === e.id ? 'rgba(56,189,248,0.12)' : 'var(--bg-elevated)',
                        borderColor: selected?.id === e.id ? 'var(--accent)' : 'var(--border-subtle)',
                      }}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                            #{e.id}
                          </span>
                          <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-mono-code font-bold text-sky-400">
                            {e.tool_name}
                          </span>
                          <span className="rounded bg-slate-500/20 px-1.5 py-0.5 font-mono-code text-[11px]">
                            @{e.target}
                          </span>
                          {e.cache_hit && (
                            <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                              CACHE
                            </span>
                          )}
                          {e.elevated && (
                            <span className="flex items-center gap-0.5 rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold text-amber-300">
                              <ShieldAlert className="h-3 w-3" /> SUDO
                            </span>
                          )}
                          {e.is_error && (
                            <span className="rounded bg-red-500/20 px-1.5 py-0.5 text-[10px] font-bold text-red-400">
                              {e.error_code || e.status || 'ERR'}
                            </span>
                          )}
                        </div>
                        <span className="font-mono-code text-[11px] tabular-nums" style={{ color: 'var(--text-muted)' }}>
                          {e.duration_ms}ms · {new Date(e.timestamp_utc).toLocaleTimeString()}
                        </span>
                      </div>
                      <div
                        className="mt-1 truncate font-mono-code text-[11px]"
                        style={{ color: 'var(--text-secondary)' }}
                      >
                        {e.snippet || e.arguments_json}
                      </div>
                    </button>
                  ))}
                </div>
              )}
            </div>

            {selected && (
              <div
                className="flex flex-col rounded-xl border p-3 text-xs lg:col-span-5"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <div
                  className="mb-2 flex items-center justify-between gap-2 border-b pb-2"
                  style={{ borderColor: 'var(--border-subtle)' }}
                >
                  <div className="font-mono-code font-semibold">
                    Entry #{selected.id} · {selected.tool_name} @{selected.target}
                  </div>
                  <button
                    type="button"
                    onClick={() => setSelected(null)}
                    className="rounded p-1 hover:opacity-80 cursor-pointer"
                    aria-label="Close detail"
                  >
                    <X className="h-3.5 w-3.5" />
                  </button>
                </div>
                <div className="mb-2 space-y-0.5 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                  <div>
                    Session: {selected.session_id} · {selected.timestamp_utc} · {selected.duration_ms}ms
                  </div>
                  {(selected.status || selected.decision || selected.error_code || selected.working_dir) && (
                    <div>
                      {[
                        selected.status && `status=${selected.status}`,
                        selected.decision && `decision=${selected.decision}`,
                        selected.error_code && `code=${selected.error_code}`,
                        selected.cache_hit ? 'cache=hit' : '',
                        selected.working_dir && `cwd=${selected.working_dir}`,
                      ]
                        .filter(Boolean)
                        .join(' · ')}
                    </div>
                  )}
                </div>
                <div className="mb-1 flex items-center justify-between">
                  <span className="text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                    Arguments
                  </span>
                  <button
                    type="button"
                    onClick={() => copyText('Arguments', prettyJSON(selected.arguments_json))}
                    className="flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer"
                  >
                    <Copy className="h-3 w-3" /> Copy
                  </button>
                </div>
                <pre
                  className="font-mono-code mb-3 max-h-48 overflow-auto rounded border p-2 text-[11px]"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                >
                  {prettyJSON(selected.arguments_json)}
                </pre>
                <div className="mb-1 flex items-center justify-between">
                  <span className="text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                    Redacted Output
                  </span>
                  <button
                    type="button"
                    onClick={() => copyText('Output', selected.output_text)}
                    className="flex items-center gap-1 text-[11px] text-sky-400 hover:underline cursor-pointer"
                  >
                    <Copy className="h-3 w-3" /> Copy
                  </button>
                </div>
                <pre
                  className="font-mono-code max-h-96 flex-1 overflow-auto rounded border p-2 text-[11px] whitespace-pre-wrap break-words"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                >
                  {selected.output_text || '(empty)'}
                </pre>
              </div>
            )}
          </div>
        </section>
      )}

      {section === 'terminals' && (
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center gap-2">
            <div className="relative min-w-[220px] flex-1">
              <Search
                className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2"
                style={{ color: 'var(--text-muted)' }}
              />
              <input
                value={termQuery}
                onChange={(e) => setTermQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void loadTerminalHistory();
                }}
                placeholder="FTS5 search across persisted terminal transcripts..."
                className="w-full rounded-lg border py-1.5 pr-3 pl-8 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </div>
          </div>

          {termHits.length > 0 && (
            <div className="mb-4 space-y-1.5">
              <div className="text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                Transcript Matches ({termHits.length})
              </div>
              {termHits.map((h, i) => (
                <button
                  key={`${h.session_id}-${i}`}
                  type="button"
                  onClick={() => void inspectTerminal(h.session_id)}
                  className="w-full rounded-lg border p-2 text-left text-xs cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex items-center justify-between gap-2 font-mono-code text-[11px]">
                    <span className="text-sky-400">
                      {h.name || h.session_id} ({h.profile || h.kind})
                    </span>
                    <span style={{ color: 'var(--text-muted)' }}>{h.timestamp}</span>
                  </div>
                  <div className="mt-1 truncate font-mono-code text-[11px]" style={{ color: 'var(--text-secondary)' }}>
                    {h.snippet}
                  </div>
                </button>
              ))}
            </div>
          )}

          <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
            <div className={selectedTerm ? 'lg:col-span-5' : 'lg:col-span-12'}>
              {termSessions.length === 0 ? (
                <div className="py-10 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
                  No persisted terminal sessions yet.
                </div>
              ) : (
                <div className="max-h-[520px] space-y-1.5 overflow-y-auto pr-1">
                  {termSessions.map((ts) => (
                    <button
                      key={ts.id}
                      type="button"
                      onClick={() => void inspectTerminal(ts.id)}
                      className="w-full rounded-lg border p-2.5 text-left text-xs cursor-pointer"
                      style={{
                        backgroundColor:
                          selectedTerm?.session.id === ts.id ? 'rgba(56,189,248,0.12)' : 'var(--bg-elevated)',
                        borderColor:
                          selectedTerm?.session.id === ts.id ? 'var(--accent)' : 'var(--border-subtle)',
                      }}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5 font-mono-code">
                          <span className="font-semibold text-sky-400">{ts.name || ts.id}</span>
                          <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px]">
                            {ts.profile || ts.kind}
                          </span>
                          <span className="rounded bg-slate-500/15 px-1.5 py-0.5 text-[10px]">{ts.status}</span>
                          {ts.exit_code !== null && ts.exit_code !== undefined && (
                            <span className="text-[10px]" style={{ color: 'var(--text-muted)' }}>
                              exit={ts.exit_code}
                            </span>
                          )}
                        </div>
                        <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                          {ts.updated_at}
                        </span>
                      </div>
                      <div className="mt-1 truncate font-mono-code text-[11px]" style={{ color: 'var(--text-secondary)' }}>
                        $ {ts.command} {ts.cwd ? `(${ts.cwd})` : ''}
                      </div>
                    </button>
                  ))}
                </div>
              )}
            </div>

            {selectedTerm && (
              <div
                className="flex flex-col rounded-xl border p-3 text-xs lg:col-span-7"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <div
                  className="mb-2 flex items-center justify-between gap-2 border-b pb-2"
                  style={{ borderColor: 'var(--border-subtle)' }}
                >
                  <div className="font-mono-code font-semibold">
                    {selectedTerm.session.name || selectedTerm.session.id} · {selectedTerm.session.command}
                  </div>
                  <button
                    type="button"
                    onClick={() => setSelectedTerm(null)}
                    className="rounded p-1 hover:opacity-80 cursor-pointer"
                    aria-label="Close transcript"
                  >
                    <X className="h-3.5 w-3.5" />
                  </button>
                </div>
                <div className="mb-2 font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                  ID: {selectedTerm.session.id} · {selectedTerm.session.status} · {selectedTerm.session.cols}x
                  {selectedTerm.session.rows} · {selectedTerm.chunks.length} chunk(s)
                </div>
                <pre
                  className="font-mono-code max-h-[440px] flex-1 overflow-auto rounded border p-2 text-[11px] whitespace-pre-wrap break-words"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                >
                  {selectedTerm.chunks.length > 0
                    ? selectedTerm.chunks.map((c) => c.text).join('')
                    : '(no transcript chunks recorded)'}
                </pre>
              </div>
            )}
          </div>
        </section>
      )}

      {section === 'inbox' && (
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center gap-2">
            <div className="relative min-w-[220px] flex-1">
              <Search
                className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2"
                style={{ color: 'var(--text-muted)' }}
              />
              <input
                value={inboxQuery}
                onChange={(e) => setInboxQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void loadInboxHistory();
                }}
                placeholder="Search persisted guidance messages & acknowledgements..."
                className="w-full rounded-lg border py-1.5 pr-3 pl-8 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </div>

            <select
              value={inboxStatus}
              onChange={(e) => setInboxStatus(e.target.value)}
              className="rounded-lg border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              <option value="">All Statuses</option>
              <option value="pending">pending</option>
              <option value="delivered">delivered</option>
              <option value="acknowledged">acknowledged</option>
            </select>
          </div>

          {inboxItems.length === 0 ? (
            <div className="py-10 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
              No persisted guidance messages found.
            </div>
          ) : (
            <div className="max-h-[540px] space-y-2 overflow-y-auto pr-1">
              {inboxItems.map((m) => (
                <div
                  key={m.id}
                  className="rounded-lg border p-2.5 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2 font-mono-code text-[11px]">
                    <div className="flex items-center gap-1.5">
                      <span className="font-semibold text-sky-400">{m.id}</span>
                      <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px]">{m.category}</span>
                      <span className="rounded bg-slate-500/15 px-1.5 py-0.5 text-[10px]">{m.status}</span>
                      {m.delivered_tool && (
                        <span className="text-[10px]" style={{ color: 'var(--text-muted)' }}>
                          via {m.delivered_tool}
                        </span>
                      )}
                    </div>
                    <span style={{ color: 'var(--text-muted)' }}>{m.created_at}</span>
                  </div>
                  <div className="mt-1 whitespace-pre-wrap">{m.text}</div>
                  {m.ack_note && (
                    <div className="mt-1 font-mono-code text-[11px] text-emerald-400">
                      Ack ({m.acknowledged_at}): {m.ack_note}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
