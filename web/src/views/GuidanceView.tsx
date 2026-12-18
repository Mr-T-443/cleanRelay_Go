import { useState } from 'react';
import { CheckCircle2, Clock, Copy, MessageSquarePlus, Send, Sparkles, Trash2 } from 'lucide-react';
import { apiRequest, copyToClipboard, formatRelativeTime } from '../lib/api';
import type { DashboardState, InboxMessage } from '../types/api';

interface GuidanceViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

const CATEGORIES: Array<{ id: string; label: string }> = [
  { id: 'instruction', label: 'Instruction' },
  { id: 'correction', label: 'Correction' },
  { id: 'feature', label: 'Feature Request' },
  { id: 'feedback', label: 'Feedback' },
];

export function GuidanceView({ state, onNotify, onRefresh }: GuidanceViewProps) {
  const [text, setText] = useState('');
  const [category, setCategory] = useState('instruction');
  const [priority, setPriority] = useState<'normal' | 'high'>('normal');
  const [targetSession, setTargetSession] = useState('');
  const [statusFilter, setStatusFilter] = useState<'all' | 'pending' | 'delivered' | 'acknowledged'>('all');
  const [sending, setSending] = useState(false);

  const services = new Map<string, typeof state.clients>();
  for (const client of state.clients) {
    if (!client.service) continue;
    const group = services.get(client.service) ?? [];
    group.push(client);
    services.set(client.service, group);
  }
  const recipient = targetSession.startsWith('service:') ? targetSession.slice(8)
    : state.clients.find(c => c.id === targetSession)?.service || targetSession || 'Any client';
  const byteLength = new TextEncoder().encode(text).length;
  const inbox = state.inbox ?? { messages: [], counts: { pending: 0, delivered: 0, acknowledged: 0, total: 0 } };
  const filtered = inbox.messages.filter((m) => statusFilter === 'all' || m.status === statusFilter);

  async function submitGuidance() {
    const trimmed = text.trim();
    if (!trimmed || sending || byteLength > 8192) return;
    setSending(true);
    try {
      await apiRequest('/api/inbox', {
        text: trimmed,
        category,
        priority,
        target_session: targetSession,
      });
      setText('');
      onNotify('Queued live guidance — persisted & ready for next MCP response', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to queue message', 'error');
    } finally {
      setSending(false);
    }
  }

  async function deleteMessage(id: string) {
    try {
      await apiRequest(`/api/inbox/${encodeURIComponent(id)}`, undefined, 'DELETE');
      onNotify(`Removed ${id}`, 'info');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Delete failed', 'error');
    }
  }

  async function clearMessages(onlyAcknowledged: boolean) {
    try {
      const res = await apiRequest<{ removed: number }>('/api/inbox/clear', { only_acknowledged: onlyAcknowledged });
      onNotify(`Cleared ${res.removed} message(s)`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Clear failed', 'error');
    }
  }

  function statusBadge(m: InboxMessage) {
    if (m.status === 'pending') {
      return (
        <span className="inline-flex items-center gap-1 rounded-full bg-amber-500/20 px-2 py-0.5 text-[10px] font-bold uppercase text-amber-300">
          <Clock className="h-3 w-3" /> Pending
        </span>
      );
    }
    if (m.status === 'delivered') {
      return (
        <span className="inline-flex items-center gap-1 rounded-full bg-sky-500/20 px-2 py-0.5 text-[10px] font-bold uppercase text-sky-300">
          <Send className="h-3 w-3" /> Delivered
        </span>
      );
    }
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-emerald-500/20 px-2 py-0.5 text-[10px] font-bold uppercase text-emerald-300">
        <CheckCircle2 className="h-3 w-3" /> Acknowledged
      </span>
    );
  }

  function renderRoutingControls() {
    return (
      <>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            {CATEGORIES.map((c) => (
              <button
                key={c.id}
                type="button"
                onClick={() => setCategory(c.id)}
                className="rounded-lg border px-2.5 py-1 text-xs font-medium transition cursor-pointer"
                style={{
                  backgroundColor: category === c.id ? 'rgba(56,189,248,0.16)' : 'var(--bg-elevated)',
                  borderColor: category === c.id ? 'var(--accent)' : 'var(--border-subtle)',
                  color: category === c.id ? 'var(--accent)' : 'var(--text-secondary)',
                }}
              >
                {c.label}
              </button>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-2 text-xs">
            <select aria-label="Choose guidance recipient"
              value={targetSession}
              onChange={(e) => setTargetSession(e.target.value)}
              className="max-w-[min(75vw,360px)] rounded-lg border px-2 py-1 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              title="Target a specific AI session or deliver to the next calling session"
            >
              <option value="">Next call from any client</option>
              <optgroup label="Next response across IPs">
                {[...services].sort().map(([name, clients]) => (
                  <option key={name} value={`service:${name}`}>{name} · {clients.length} connections</option>
                ))}
              </optgroup>
              <optgroup label="Specific session, OAuth connection or endpoint">
              {state.clients.map((cl) => (
                <option key={cl.id} value={cl.id}>
                  {cl.service || cl.name || 'Unknown'} · {cl.id.startsWith('oauth:') ? 'OAuth connection' : cl.remote} · {cl.id.slice(-8)} · {cl.last_tool || cl.last_method}
                </option>
              ))}
              </optgroup>
            </select>

            <button
              type="button"
              onClick={() => setPriority(priority === 'high' ? 'normal' : 'high')}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1 font-semibold cursor-pointer"
              style={{
                backgroundColor: priority === 'high' ? 'rgba(245,158,11,0.18)' : 'var(--bg-elevated)',
                borderColor: priority === 'high' ? 'rgba(245,158,11,0.5)' : 'var(--border-subtle)',
                color: priority === 'high' ? '#fbbf24' : 'var(--text-secondary)',
              }}
            >
              <Sparkles className="h-3 w-3" /> {priority === 'high' ? 'HIGH (Deliver First)' : 'Normal'}
            </button>
          </div>
        </div>
      </>
    );
  }

  function renderComposer() {
    return (
      <>
        <p className="truncate text-xs">Sending to <strong style={{color:"var(--accent)"}}>{recipient}</strong></p>
        <textarea aria-label="Instructions"
          rows={3}
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
              e.preventDefault();
              void submitGuidance();
            }
          }}
          placeholder="e.g. Keep the default port at 9494, add edge-case tests for empty inputs, and skip modifying config.ini..."
          className="w-full rounded-lg border p-3 text-sm"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        />

        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
            Press <kbd className="rounded border px-1 py-0.5 font-mono-code">Ctrl+Enter</kbd> to queue immediately.{' '}
            <span className="font-mono-code tabular-nums">{byteLength}/8192</span> bytes {byteLength > 8192 && <strong role="alert">Shorten the message to send.</strong>}
          </span>
          <button
            type="button"
            disabled={!text.trim() || sending || byteLength > 8192}
            onClick={() => void submitGuidance()}
            className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
          >
            <Send className="h-3.5 w-3.5" /> {sending ? 'Queueing...' : 'Queue message'}
          </button>
        </div>
      </>
    );
  }

  function renderQueue() {
    return (
      <>
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {(['all', 'pending', 'delivered', 'acknowledged'] as const).map((st) => (
                <button
                  key={st}
                  type="button"
                  onClick={() => setStatusFilter(st)}
                  className="rounded-lg border px-2.5 py-1 text-xs font-medium capitalize cursor-pointer"
                  style={{
                    backgroundColor: statusFilter === st ? 'rgba(56,189,248,0.14)' : 'var(--bg-elevated)',
                    borderColor: statusFilter === st ? 'var(--accent)' : 'var(--border-subtle)',
                    color: statusFilter === st ? 'var(--accent)' : 'var(--text-secondary)',
                  }}
                >
                  {st}
                </button>
              ))}
            </div>

            <div className="flex items-center gap-2">
              {inbox.counts.acknowledged > 0 && (
                <button
                  type="button"
                  onClick={() => void clearMessages(true)}
                  className="rounded-lg border px-2.5 py-1 text-xs cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  Clear Acknowledged
                </button>
              )}
              {inbox.counts.total > 0 && (
                <button
                  type="button"
                  onClick={() => void clearMessages(false)}
                  className="rounded-lg border border-red-500/40 bg-red-500/10 px-2.5 py-1 text-xs text-red-300 hover:bg-red-500/20 cursor-pointer"
                >
                  Clear All
                </button>
              )}
            </div>
          </div>

          {filtered.length === 0 ? (
            <div className="py-10 text-center text-xs" style={{ color: 'var(--text-muted)' }}>
              No guidance messages in this view. Submit instructions above to steer the active AI session in real time.
            </div>
          ) : (
            <div className="space-y-2">
              {filtered.map((m) => (
                <div
                  key={m.id}
                  className="rounded-lg border p-3 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      {statusBadge(m)}
                      <span className="font-mono-code font-semibold text-sky-400">{m.id}</span>
                      <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px] uppercase">{m.category}</span>
                      {m.priority === 'high' && (
                        <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold uppercase text-amber-300">
                          HIGH
                        </span>
                      )}
                      {m.target_session && (
                        <span className="rounded bg-purple-500/20 px-1.5 py-0.5 font-mono-code text-[10px] text-purple-300">
                          target: {m.target_session}
                        </span>
                      )}
                    </div>

                    <div className="flex items-center gap-2">
                      <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
                        Queued {m.created_at}
                        {m.delivered_at ? ` · Sent ${m.delivered_at}` : ''}
                        {m.delivered_tool ? ` via ${m.delivered_tool}` : ''}
                        {m.acknowledged_at ? ` · Acked ${m.acknowledged_at}` : ''}
                      </span>
                      <button
                        type="button"
                        onClick={() =>
                          void copyToClipboard(m.text).then((ok) =>
                            onNotify(ok ? 'Message copied' : 'Clipboard unavailable', ok ? 'ok' : 'error'),
                          )
                        }
                        className="rounded p-1 hover:bg-slate-500/20 cursor-pointer"
                        style={{ color: 'var(--text-muted)' }}
                        aria-label={`Copy ${m.id}`}
                        title="Copy text"
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </button>
                      <button
                        type="button"
                        onClick={() => void deleteMessage(m.id)}
                        className="rounded p-1 text-red-400 hover:bg-red-500/15 cursor-pointer"
                        aria-label={`Delete ${m.id}`}
                        title={m.status === 'pending' ? 'Cancel before delivery' : 'Delete message'}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>

                  <div className="mt-2 whitespace-pre-wrap text-sm">{m.text}</div>

                  {m.ack_note && (
                    <div className="mt-1.5 font-mono-code text-[11px] text-emerald-400">
                      Ack: {m.ack_note}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </section>
      </>
    );
  }

  return (
    <div className="space-y-4">
      <div className="section-lead"><div><h1>Live guidance</h1><p>Send a correction or instruction while a task runs.</p></div></div>
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <MessageSquarePlus className="h-4 w-4 text-sky-400" />
            <div>
              <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
                Recipient
              </h2>
              <p className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
                A service follows rotating IPs. Only the next matching response receives your message.
                Shared connections can include multiple chats. Keep secrets out of guidance.
              </p>
            </div>
          </div>

          <div className="flex items-center gap-2 font-mono-code text-xs tabular-nums">
            <span className="rounded-full bg-amber-500/15 px-2.5 py-0.5 text-amber-300">
              {inbox.counts.pending} pending
            </span>
            <span className="rounded-full bg-sky-500/15 px-2.5 py-0.5 text-sky-300">
              {inbox.counts.delivered} delivered
            </span>
            <span className="rounded-full bg-emerald-500/15 px-2.5 py-0.5 text-emerald-300">
              {inbox.counts.acknowledged} acked
            </span>
          </div>
        </div>

        <div className="recipient-grid">
          <button aria-pressed={!targetSession} onClick={() => setTargetSession('')}>
            <strong>Any client</strong><span>First available response</span>
          </button>
          {[...services].map(([name, clients]) => (
            <button key={name} aria-pressed={targetSession === 'service:' + name} onClick={()=>setTargetSession('service:' + name)}>
              <strong>{name}</strong>
              <span>{clients.length} {clients.length === 1 ? 'connection' : 'connections'} · {formatRelativeTime(clients[0].last_seen)}</span>
            </button>
          ))}
        </div>
        <div className="space-y-3">
          {renderRoutingControls()}

          {renderComposer()}
        </div>
      </section>

      {renderQueue()}
    </div>
  );
}
