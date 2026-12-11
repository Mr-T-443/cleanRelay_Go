import { useMemo, useState } from 'react';
import { ChevronDown, ChevronRight, Download, Pause, Play, Trash2 } from 'lucide-react';
import { apiRequest } from '../lib/api';
import type { DashboardState, LogEntry, LogLevel } from '../types/api';

interface LogsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

const LEVELS: LogLevel[] = ['trace', 'debug', 'info', 'warn', 'error'];
const BUFFER_SIZES = [500, 2000, 5000, 10000, 20000];

const LEVEL_STYLES: Record<LogLevel, string> = {
  trace: 'bg-slate-500/20 text-slate-300',
  debug: 'bg-cyan-500/20 text-cyan-300',
  info: 'bg-emerald-500/20 text-emerald-400',
  warn: 'bg-amber-500/20 text-amber-300',
  error: 'bg-red-500/20 text-red-400',
};

export function LogsView({ state, onNotify, onRefresh }: LogsViewProps) {
  const [levelFilter, setLevelFilter] = useState<string>('all');
  const [compFilter, setCompFilter] = useState<string>('all');
  const [deviceFilter, setDeviceFilter] = useState<string>('all');
  const [toolFilter, setToolFilter] = useState<string>('all');
  const [sessionFilter, setSessionFilter] = useState<string>('all');
  const [errorsOnly, setErrorsOnly] = useState(false);
  const [paused, setPaused] = useState(false);
  const [frozenLogs, setFrozenLogs] = useState<LogEntry[]>([]);
  const [query, setQuery] = useState('');
  const [expandedSeqs, setExpandedSeqs] = useState<Set<string>>(new Set());

  const sourceLogs = paused ? frozenLogs : state.logs;

  const facets = useMemo(() => {
    const components = new Set<string>();
    const devices = new Set<string>();
    const tools = new Set<string>();
    const sessions = new Set<string>();
    for (const l of sourceLogs) {
      if (l.component) components.add(l.component);
      if (l.device) devices.add(l.device);
      if (l.tool) tools.add(l.tool);
      if (l.session_id) sessions.add(l.session_id);
    }
    return {
      components: Array.from(components).sort(),
      devices: Array.from(devices).sort(),
      tools: Array.from(tools).sort(),
      sessions: Array.from(sessions).sort(),
    };
  }, [sourceLogs]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return sourceLogs.filter((l) => {
      if (errorsOnly && l.level !== 'error' && l.level !== 'warn' && !l.error) return false;
      if (levelFilter !== 'all' && l.level !== levelFilter) return false;
      if (compFilter !== 'all' && l.component !== compFilter) return false;
      if (deviceFilter !== 'all' && (l.device ?? '') !== deviceFilter) return false;
      if (toolFilter !== 'all' && (l.tool ?? '') !== toolFilter) return false;
      if (sessionFilter !== 'all' && (l.session_id ?? '') !== sessionFilter) return false;
      if (q) {
        const fieldsText = l.fields ? Object.entries(l.fields).map(([k, v]) => `${k}=${v}`).join(' ') : '';
        const hay = `${l.component} ${l.level} ${l.message} ${l.error ?? ''} ${l.device ?? ''} ${l.tool ?? ''} ${l.session_id ?? ''} ${l.client_name ?? ''} ${l.request_id ?? ''} ${fieldsText}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [sourceLogs, errorsOnly, levelFilter, compFilter, deviceFilter, toolFilter, sessionFilter, query]);

  function togglePause() {
    if (!paused) {
      setFrozenLogs(state.logs);
      setPaused(true);
    } else {
      setPaused(false);
    }
  }

  function toggleExpand(key: string) {
    setExpandedSeqs((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  async function changeServerLevel(level: LogLevel) {
    try {
      await apiRequest('/api/settings', { log_level: level });
      onNotify(`Server log level set to ${level}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to update log level', 'error');
    }
  }

  async function changeBufferSize(maxEntries: number) {
    try {
      await apiRequest('/api/settings', { log_max_entries: maxEntries });
      onNotify(`Diagnostic ring buffer resized to ${maxEntries} entries`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to update buffer size', 'error');
    }
  }

  async function clearLogs() {
    try {
      await apiRequest('/api/logs/clear', {});
      setFrozenLogs([]);
      setExpandedSeqs(new Set());
      onNotify('Diagnostic log buffer cleared', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to clear logs', 'error');
    }
  }

  function exportLogs(format: 'log' | 'jsonl') {
    const text =
      format === 'jsonl'
        ? filtered.map((l) => JSON.stringify(l)).join('\n')
        : filtered
            .map((l) => {
              const ctxParts = [
                l.device ? `dev=${l.device}` : '',
                l.tool ? `tool=${l.tool}` : '',
                l.session_id ? `sess=${l.session_id}` : '',
                l.request_id ? `req=${l.request_id}` : '',
                l.duration_ms ? `ms=${l.duration_ms}` : '',
                l.error ? `err=${l.error}` : '',
              ].filter(Boolean);
              const ctxStr = ctxParts.length > 0 ? ` {${ctxParts.join(' ')}}` : '';
              return `${l.ts} [${l.level.toUpperCase()}] [${l.component}] ${l.message}${ctxStr}`;
            })
            .join('\n');
    const blob = new Blob([text], { type: format === 'jsonl' ? 'application/x-ndjson' : 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `cleanrelay-diagnostics-${new Date().toISOString().slice(0, 19).replace(/:/g, '-')}.${format}`;
    a.click();
    URL.revokeObjectURL(url);
  }

  return (
    <section
      className="rounded-xl border p-4"
      style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
    >
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Verbose Diagnostic Logs ({filtered.length} / {sourceLogs.length} · cap {state.settings.log_max_entries ?? 2000})
          </h2>
          <p className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
            Structured real-time diagnostics with full timestamps, session/device/tool execution context, errors, and fields.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <label className="flex items-center gap-1.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            Level
            <select
              value={state.settings.log_level}
              onChange={(e) => void changeServerLevel(e.target.value as LogLevel)}
              className="rounded-lg border px-2 py-1 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              {LEVELS.map((lv) => (
                <option key={lv} value={lv}>
                  {lv}
                </option>
              ))}
            </select>
          </label>

          <label className="flex items-center gap-1.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            Buffer
            <select
              value={state.settings.log_max_entries ?? 2000}
              onChange={(e) => void changeBufferSize(Number(e.target.value))}
              className="rounded-lg border px-2 py-1 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              {BUFFER_SIZES.map((sz) => (
                <option key={sz} value={sz}>
                  {sz}
                </option>
              ))}
            </select>
          </label>

          <button
            type="button"
            onClick={togglePause}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{
              backgroundColor: paused ? 'rgba(245,158,11,0.16)' : 'var(--bg-elevated)',
              borderColor: paused ? 'rgba(245,158,11,0.5)' : 'var(--border-subtle)',
              color: paused ? '#fbbf24' : undefined,
            }}
          >
            {paused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
            {paused ? 'Resume' : 'Pause'}
          </button>

          <button
            type="button"
            onClick={() => exportLogs('log')}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Download className="h-3.5 w-3.5" /> .log
          </button>

          <button
            type="button"
            onClick={() => exportLogs('jsonl')}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Download className="h-3.5 w-3.5" /> JSONL
          </button>

          <button
            type="button"
            onClick={() => void clearLogs()}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Trash2 className="h-3.5 w-3.5" /> Clear
          </button>
        </div>
      </div>

      <div className="mb-3 grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-7">
        <select
          value={levelFilter}
          onChange={(e) => setLevelFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Levels</option>
          {LEVELS.map((lv) => (
            <option key={lv} value={lv}>
              {lv.toUpperCase()}
            </option>
          ))}
        </select>

        <select
          value={compFilter}
          onChange={(e) => setCompFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Components</option>
          {facets.components.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>

        <select
          value={deviceFilter}
          onChange={(e) => setDeviceFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Devices</option>
          {facets.devices.map((d) => (
            <option key={d} value={d}>
              dev: {d}
            </option>
          ))}
        </select>

        <select
          value={toolFilter}
          onChange={(e) => setToolFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Tools</option>
          {facets.tools.map((t) => (
            <option key={t} value={t}>
              tool: {t}
            </option>
          ))}
        </select>

        <select
          value={sessionFilter}
          onChange={(e) => setSessionFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 font-mono-code text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Sessions ({facets.sessions.length})</option>
          {facets.sessions.map((s) => (
            <option key={s} value={s}>
              {s}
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
          Warn / Errors
        </label>

        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Search message, error, fields..."
          className="rounded-lg border px-3 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        />
      </div>

      <div
        className="font-mono-code max-h-[600px] overflow-auto rounded-lg border p-2 text-xs"
        style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
      >
        {filtered.length === 0 ? (
          <div className="py-8 text-center font-sans text-sm" style={{ color: 'var(--text-muted)' }}>
            No log entries match the active filters.
          </div>
        ) : (
          filtered.slice(0, 600).map((l, i) => {
            const key = l.seq ? `seq-${l.seq}` : `${l.ts}-${l.component}-${i}`;
            const hasDetails = Boolean(
              l.error || l.session_id || l.device || l.tool || l.request_id || (l.fields && Object.keys(l.fields).length > 0),
            );
            const isOpen = expandedSeqs.has(key);
            return (
              <div key={key} className="border-b py-1.5 last:border-b-0" style={{ borderColor: 'var(--border-subtle)' }}>
                <div
                  onClick={() => hasDetails && toggleExpand(key)}
                  className={`grid grid-cols-[16px_156px_54px_54px_1fr] items-start gap-2 ${hasDetails ? 'cursor-pointer' : ''}`}
                >
                  <span style={{ color: 'var(--text-muted)' }}>
                    {hasDetails ? (isOpen ? <ChevronDown className="mt-0.5 h-3.5 w-3.5" /> : <ChevronRight className="mt-0.5 h-3.5 w-3.5" />) : null}
                  </span>
                  <span className="tabular-nums" style={{ color: 'var(--text-muted)' }}>
                    {l.ts}
                  </span>
                  <span>
                    <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${LEVEL_STYLES[l.level] ?? ''}`}>
                      {l.level}
                    </span>
                  </span>
                  <span className="font-semibold text-sky-400">{l.component}</span>
                  <div className="min-w-0">
                    <span className="break-words whitespace-pre-wrap">{l.message}</span>
                    <div className="mt-0.5 flex flex-wrap gap-1.5 text-[10px]">
                      {l.device && (
                        <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-amber-300">dev:{l.device}</span>
                      )}
                      {l.tool && (
                        <span className="rounded bg-sky-500/15 px-1.5 py-0.5 text-sky-300">tool:{l.tool}</span>
                      )}
                      {l.client_name && (
                        <span className="rounded bg-purple-500/15 px-1.5 py-0.5 text-purple-300">{l.client_name}</span>
                      )}
                      {l.duration_ms ? (
                        <span className="rounded bg-slate-500/20 px-1.5 py-0.5" style={{ color: 'var(--text-secondary)' }}>
                          {l.duration_ms}ms
                        </span>
                      ) : null}
                      {l.error && (
                        <span className="rounded bg-red-500/20 px-1.5 py-0.5 text-red-300">err: {l.error}</span>
                      )}
                    </div>
                  </div>
                </div>

                {isOpen && hasDetails && (
                  <div
                    className="mt-1.5 ml-6 rounded border p-2 text-[11px]"
                    style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                  >
                    <div className="flex flex-wrap gap-x-4 gap-y-1" style={{ color: 'var(--text-secondary)' }}>
                      {l.seq != null && <span>Seq: #{l.seq}</span>}
                      {l.session_id && <span>Session: {l.session_id}</span>}
                      {l.request_id && <span>Audit ID: {l.request_id}</span>}
                      {l.device && <span>Device: {l.device}</span>}
                      {l.tool && <span>Tool: {l.tool}</span>}
                      {l.duration_ms ? <span>Duration: {l.duration_ms}ms</span> : null}
                    </div>
                    {l.error && <div className="mt-1 text-red-300">Error: {l.error}</div>}
                    {l.fields && Object.keys(l.fields).length > 0 && (
                      <div className="mt-1 flex flex-wrap gap-2">
                        {Object.entries(l.fields).map(([fk, fv]) => (
                          <span
                            key={fk}
                            className="rounded border px-1.5 py-0.5"
                            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                          >
                            <span style={{ color: 'var(--text-muted)' }}>{fk}=</span>
                            <span>{fv}</span>
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          })
        )}
      </div>
    </section>
  );
}
