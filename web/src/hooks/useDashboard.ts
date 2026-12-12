import { useCallback, useEffect, useRef, useState } from 'react';
import { getAdminSecret } from '../lib/api';
import type {
  ActiveExec,
  ApprovalRule,
  AuditEntry,
  CacheMetrics,
  ClientRecord,
  DashboardState,
  ExecSession,
  InboxSnapshot,
  LiveTickPayload,
  LogEntry,
  PendingRequest,
  SafetyEvent,
  SettingsChangedPayload,
  StatsSnapshot,
  ToolMetric,
  TunnelState,
} from '../types/api';

export interface ToastItem {
  id: number;
  message: string;
  tone: 'info' | 'ok' | 'error';
}

function normalizeState(data: DashboardState): DashboardState {
  return {
    ...data,
    settings: {
      ...data.settings,
      recent_projects: data.settings?.recent_projects ?? [],
      ssh_profiles: data.settings?.ssh_profiles ?? [],
    },
    host_info: {
      ...data.host_info,
      disks: data.host_info?.disks ?? [],
      nets: data.host_info?.nets ?? [],
    },
    cache: {
      ...data.cache,
      hot_files: data.cache?.hot_files ?? [],
    },
    timeseries: data.timeseries ?? [],
    clients: data.clients ?? [],
    tools: data.tools ?? [],
    tool_metrics: data.tool_metrics ?? [],
    execs: data.execs ?? [],
    active_execs: data.active_execs ?? [],
    pending: data.pending ?? [],
    approval_rules: data.approval_rules ?? [],
    inbox: data.inbox ?? { messages: [], counts: { pending: 0, delivered: 0, acknowledged: 0, total: 0 } },
    audit: data.audit ?? [],
    safety_events: data.safety_events ?? [],
    logs: data.logs ?? [],
  };
}

export function useDashboard() {
  const [state, setState] = useState<DashboardState | null>(null);
  const [sseConnected, setSseConnected] = useState(false);
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const [theme, setTheme] = useState<'dark' | 'light'>(() => {
    const saved = localStorage.getItem('web2pc-theme');
    return saved === 'light' ? 'light' : 'dark';
  });

  const stateVerRef = useRef<string>('');
  const pendingLogsRef = useRef<LogEntry[]>([]);
  const pendingAuditRef = useRef<AuditEntry[]>([]);
  const flushTimerRef = useRef<number | null>(null);

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('web2pc-theme', theme);
  }, [theme]);

  const notify = useCallback((message: string, tone: ToastItem['tone'] = 'info') => {
    const id = Date.now() + Math.floor(Math.random() * 1000);
    setToasts((prev) => [...prev.slice(-3), { id, message, tone }]);
    window.setTimeout(() => {
      setToasts((prev) => prev.filter((t) => t.id !== id));
    }, 3400);
  }, []);

  const refresh = useCallback(
    async (conditional = false) => {
      try {
        const ver = conditional ? stateVerRef.current : '';
        const url = ver ? `/api/state?since_ver=${encodeURIComponent(ver)}` : '/api/state';
        const res = await fetch(url, {
          headers: { 'X-Web2Pc-Admin': getAdminSecret() },
        });
        if (res.status === 304) return;
        const data = (await res.json().catch(() => ({}))) as { error?: string } & DashboardState;
        if (!res.ok) {
          throw new Error(data.error || `${res.status} ${res.statusText}`);
        }
        const headerVer = res.headers.get('X-State-Ver') || data.state_ver || '';
        if (headerVer) stateVerRef.current = headerVer;
        setState(normalizeState(data));
      } catch (err) {
        notify(err instanceof Error ? err.message : 'Failed to load state', 'error');
      }
    },
    [notify],
  );

  useEffect(() => {
    const scheduleFlush = () => {
      if (flushTimerRef.current !== null) return;
      flushTimerRef.current = window.setTimeout(() => {
        flushTimerRef.current = null;
        const logBatch = pendingLogsRef.current;
        const auditBatch = pendingAuditRef.current;
        if (logBatch.length === 0 && auditBatch.length === 0) return;
        pendingLogsRef.current = [];
        pendingAuditRef.current = [];

        setState((prev) => {
          if (!prev) return prev;
          let nextLogs = prev.logs;
          let nextAudit = prev.audit;

          if (logBatch.length > 0) {
            const cap = prev.settings.log_max_entries ?? 2000;
            const reversed = [...logBatch].reverse();
            nextLogs = [...reversed, ...prev.logs].slice(0, cap);
          }

          if (auditBatch.length > 0) {
            const byId = new Map<string, AuditEntry>();
            const order: string[] = [];
            for (let i = auditBatch.length - 1; i >= 0; i--) {
              const e = auditBatch[i];
              if (!byId.has(e.id)) {
                byId.set(e.id, e);
                order.push(e.id);
              }
            }
            const merged: AuditEntry[] = [];
            for (const id of order) {
              const entry = byId.get(id);
              if (entry) merged.push(entry);
            }
            for (const existing of prev.audit) {
              if (!byId.has(existing.id)) merged.push(existing);
            }
            nextAudit = merged.slice(0, 500);
          }

          return { ...prev, logs: nextLogs, audit: nextAudit };
        });
      }, 80);
    };

    const es = new EventSource(`/api/events?admin=${encodeURIComponent(getAdminSecret())}`);

    es.addEventListener('connected', () => {
      setSseConnected(true);
      void refresh(stateVerRef.current !== '');
    });

    es.onerror = () => {
      setSseConnected(false);
    };

    es.addEventListener('state', () => void refresh(false));

    es.addEventListener('execs_changed', (e) => {
      try {
        const parsed = JSON.parse((e as MessageEvent).data) as ExecSession[] | { ok?: boolean };
        if (Array.isArray(parsed)) {
          setState((prev) => (prev ? { ...prev, execs: parsed } : prev));
          return;
        }
      } catch {
        // Fallback below
      }
      void refresh(false);
    });

    es.addEventListener('active_execs_changed', (e) => {
      try {
        const parsed = JSON.parse((e as MessageEvent).data) as ActiveExec[];
        if (Array.isArray(parsed)) {
          setState((prev) => (prev ? { ...prev, active_execs: parsed } : prev));
        }
      } catch {
        // Ignore malformed event
      }
    });

    es.addEventListener('settings_changed', (e) => {
      try {
        const payload = JSON.parse((e as MessageEvent).data) as SettingsChangedPayload;
        if (payload?.settings) {
          setState((prev) => {
            if (!prev) return prev;
            return {
              ...prev,
              settings: {
                ...payload.settings,
                recent_projects: payload.settings.recent_projects ?? [],
                ssh_profiles: payload.settings.ssh_profiles ?? [],
              },
              connection_modes: payload.connection_modes ?? prev.connection_modes,
              mcp_url: payload.mcp_url !== undefined ? payload.mcp_url : prev.mcp_url,
              instructions_chars:
                payload.instructions_chars !== undefined ? payload.instructions_chars : prev.instructions_chars,
              instructions_err:
                payload.instructions_err !== undefined ? payload.instructions_err : prev.instructions_err,
            };
          });
          return;
        }
      } catch {
        // Fallback below
      }
      void refresh(false);
    });

    es.addEventListener('approval_rules_changed', (e) => {
      const rules = JSON.parse((e as MessageEvent).data) as ApprovalRule[];
      setState((prev) => (prev ? { ...prev, approval_rules: rules ?? [] } : prev));
    });

    es.addEventListener('tunnel_changed', (e) => {
      const tunnel = JSON.parse((e as MessageEvent).data) as TunnelState;
      setState((prev) => (prev ? { ...prev, tunnel } : prev));
      if (tunnel.public_url) void refresh(false);
    });

    es.addEventListener('live_tick', (e) => {
      const tick = JSON.parse((e as MessageEvent).data) as LiveTickPayload;
      setState((prev) => {
        if (!prev) return prev;
        const nextSeries = [...prev.timeseries];
        const last = nextSeries[nextSeries.length - 1];
        if (!last || last.ts !== tick.sample.ts) {
          nextSeries.push(tick.sample);
          if (nextSeries.length > 120) nextSeries.shift();
        }
        return {
          ...prev,
          host_info: { ...tick.host_info, disks: tick.host_info?.disks ?? [], nets: tick.host_info?.nets ?? [] },
          runtime: tick.runtime,
          stats: tick.stats,
          history_stats: tick.history_stats ?? prev.history_stats,
          cache: { ...tick.cache, hot_files: tick.cache?.hot_files ?? [] },
          sessions: tick.sessions,
          connection_modes: {
            ...prev.connection_modes,
            sse_subscribers: tick.sse_subscribers,
          },
          timeseries: nextSeries,
        };
      });
    });

    es.addEventListener('stats', (e) => {
      const stats = JSON.parse((e as MessageEvent).data) as StatsSnapshot;
      setState((prev) => (prev ? { ...prev, stats } : prev));
    });

    es.addEventListener('cache_changed', (e) => {
      const cache = JSON.parse((e as MessageEvent).data) as CacheMetrics;
      setState((prev) => (prev ? { ...prev, cache: { ...cache, hot_files: cache?.hot_files ?? [] } } : prev));
    });

    es.addEventListener('clients_changed', (e) => {
      const clients = JSON.parse((e as MessageEvent).data) as ClientRecord[];
      setState((prev) => (prev ? { ...prev, clients: clients ?? [] } : prev));
    });

    es.addEventListener('tool_metrics_changed', (e) => {
      const tool_metrics = JSON.parse((e as MessageEvent).data) as ToolMetric[];
      setState((prev) => (prev ? { ...prev, tool_metrics: tool_metrics ?? [] } : prev));
    });

    es.addEventListener('pending_added', (e) => {
      const req = JSON.parse((e as MessageEvent).data) as PendingRequest;
      setState((prev) => {
        if (!prev) return prev;
        const filtered = prev.pending.filter((p) => p.id !== req.id);
        return { ...prev, pending: [...filtered, req] };
      });
      notify(`Approval required: ${req.tool} — ${req.summary}`, 'info');
    });

    es.addEventListener('pending_resolved', (e) => {
      const { id } = JSON.parse((e as MessageEvent).data) as { id: string };
      setState((prev) => (prev ? { ...prev, pending: prev.pending.filter((p) => p.id !== id) } : prev));
    });

    es.addEventListener('audit_added', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as AuditEntry;
      pendingAuditRef.current.push(entry);
      scheduleFlush();
    });

    es.addEventListener('audit_updated', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as AuditEntry;
      pendingAuditRef.current.push(entry);
      scheduleFlush();
    });

    es.addEventListener('audit_cleared', () => {
      pendingAuditRef.current = [];
      setState((prev) => (prev ? { ...prev, audit: [] } : prev));
    });

    es.addEventListener('log_added', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as LogEntry;
      pendingLogsRef.current.push(entry);
      scheduleFlush();
    });

    es.addEventListener('logs_cleared', () => {
      pendingLogsRef.current = [];
      setState((prev) => (prev ? { ...prev, logs: [] } : prev));
    });

    es.addEventListener('safety_event', (e) => {
      const ev = JSON.parse((e as MessageEvent).data) as SafetyEvent;
      setState((prev) => (prev ? { ...prev, safety_events: [ev, ...(prev.safety_events ?? [])].slice(0, 100) } : prev));
    });

    es.addEventListener('inbox_changed', (e) => {
      const inbox = JSON.parse((e as MessageEvent).data) as InboxSnapshot;
      setState((prev) => (prev ? { ...prev, inbox } : prev));
    });

    return () => {
      if (flushTimerRef.current !== null) window.clearTimeout(flushTimerRef.current);
      es.close();
    };
  }, [notify, refresh]);

  return {
    state,
    sseConnected,
    toasts,
    theme,
    toggleTheme: () => setTheme((t) => (t === 'dark' ? 'light' : 'dark')),
    notify,
    refresh: () => refresh(false),
  };
}
