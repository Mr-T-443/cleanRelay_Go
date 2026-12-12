import { useEffect, useState } from 'react';
import {
  CheckCircle2,
  Copy,
  FileCode,
  FileText,
  FolderOpen,
  KeyRound,
  Plus,
  RefreshCw,
  Save,
  Shield,
  ShieldCheck,
  Sliders,
  Trash2,
  XCircle,
  Zap,
} from 'lucide-react';
import { apiRequest, copyToClipboard, formatBytes } from '../lib/api';
import type { DashboardState, SSHProfile, SSHTestResult } from '../types/api';

interface SettingsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

type SettingsTab = 'general' | 'runtime' | 'instructions' | 'ssh';

interface SSHFormState {
  name: string;
  host: string;
  port: string;
  user: string;
  key_path: string;
  passphrase: string;
  password: string;
  default_cwd: string;
  tags: string;
  allow_sudo: boolean;
  clear_passphrase: boolean;
  clear_password: boolean;
  insecure_host_key: boolean;
  description: string;
  editingExisting: boolean;
  has_passphrase: boolean;
  has_password: boolean;
}

const EMPTY_SSH_FORM: SSHFormState = {
  name: '',
  host: '',
  port: '22',
  user: 'root',
  key_path: '',
  passphrase: '',
  password: '',
  default_cwd: '',
  tags: '',
  allow_sudo: false,
  clear_passphrase: false,
  clear_password: false,
  insecure_host_key: false,
  description: '',
  editingExisting: false,
  has_passphrase: false,
  has_password: false,
};

export function SettingsView({ state, onNotify, onRefresh }: SettingsViewProps) {
  const [tab, setTab] = useState<SettingsTab>('general');
  const [projectPath, setProjectPath] = useState(state.settings.project_root);
  const [picking, setPicking] = useState(false);

  const [approvalSec, setApprovalSec] = useState(String(state.settings.approval_timeout_sec));
  const [maxConc, setMaxConc] = useState(String(state.settings.max_concurrency));
  const [maxOut, setMaxOut] = useState(String(state.settings.max_output_chars));

  const [instrFile, setInstrFile] = useState(state.settings.system_instructions_file ?? '');
  const [instrText, setInstrText] = useState(state.settings.system_instructions_text ?? '');

  const [sshForm, setSSHForm] = useState<SSHFormState>(EMPTY_SSH_FORM);
  const [sshDiag, setSSHDiag] = useState<SSHTestResult | null>(null);
  const [sshStatusMap, setSSHStatusMap] = useState<Record<string, SSHTestResult>>({});
  const [sshBusy, setSSHBusy] = useState<string>('');
  const [iniPreview, setIniPreview] = useState<string>('');
  const [rotatingTok, setRotatingTok] = useState(false);

  useEffect(() => {
    setProjectPath(state.settings.project_root);
  }, [state.settings.project_root]);

  useEffect(() => {
    setApprovalSec(String(state.settings.approval_timeout_sec));
    setMaxConc(String(state.settings.max_concurrency));
    setMaxOut(String(state.settings.max_output_chars));
  }, [state.settings.approval_timeout_sec, state.settings.max_concurrency, state.settings.max_output_chars]);

  useEffect(() => {
    setInstrFile(state.settings.system_instructions_file ?? '');
    setInstrText(state.settings.system_instructions_text ?? '');
  }, [state.settings.system_instructions_file, state.settings.system_instructions_text]);

  const limitsDirty =
    approvalSec !== String(state.settings.approval_timeout_sec) ||
    maxConc !== String(state.settings.max_concurrency) ||
    maxOut !== String(state.settings.max_output_chars);

  const instrDirty =
    instrFile !== (state.settings.system_instructions_file ?? '') ||
    instrText !== (state.settings.system_instructions_text ?? '');

  const limitsError = (() => {
    const a = Number(approvalSec);
    const c = Number(maxConc);
    const o = Number(maxOut);
    if (!Number.isFinite(a) || a < 10 || a > 3600) return 'Approval timeout must be between 10 and 3600 seconds.';
    if (!Number.isFinite(c) || c < 1 || c > 64) return 'Max concurrency must be between 1 and 64.';
    if (!Number.isFinite(o) || o < 4000 || o > 500000) return 'Max output chars must be between 4,000 and 500,000.';
    return '';
  })();

  const sshPortNum = Number(sshForm.port);
  const sshValidationError =
    sshForm.name.trim() && sshForm.host.trim()
      ? !Number.isFinite(sshPortNum) || sshPortNum < 1 || sshPortNum > 65535
        ? 'SSH port must be between 1 and 65535.'
        : ''
      : '';

  async function saveProject(targetPath: string) {
    const trimmed = targetPath.trim();
    if (!trimmed) return;
    try {
      await apiRequest('/api/project', { path: trimmed });
      onNotify(`Workspace switched to ${trimmed}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Workspace switch failed', 'error');
    }
  }

  async function browseFolder() {
    setPicking(true);
    try {
      const res = await apiRequest<{ status: string; error?: string }>('/api/pick-folder', {});
      if (res.status === 'ok') {
        onNotify('Workspace updated', 'ok');
        onRefresh();
      } else if (res.error) {
        onNotify(res.error, 'info');
      }
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Folder picker failed', 'error');
    } finally {
      setPicking(false);
    }
  }

  async function updateToggle(payload: Record<string, boolean>, msg: string, tone: 'ok' | 'info' = 'ok') {
    try {
      await apiRequest('/api/settings', payload);
      onNotify(msg, tone);
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Update failed', 'error');
    }
  }

  async function rotateMasterToken() {
    setRotatingTok(true);
    try {
      await apiRequest('/api/token/rotate', {});
      onNotify('Master MCP token rotated — copy the new MCP URL', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Token rotation failed', 'error');
    } finally {
      setRotatingTok(false);
    }
  }

  async function loadConfigINI() {
    if (iniPreview) {
      setIniPreview('');
      return;
    }
    try {
      const res = await apiRequest<{ ini: string }>('/api/config/ini');
      setIniPreview(res.ini);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to fetch INI config', 'error');
    }
  }

  async function saveRuntimeLimits() {
    if (limitsError) {
      onNotify(limitsError, 'error');
      return;
    }
    try {
      await apiRequest('/api/settings', {
        approval_timeout_sec: Number(approvalSec),
        max_concurrency: Number(maxConc),
        max_output_chars: Number(maxOut),
      });
      onNotify('Runtime limits saved', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Invalid runtime limits', 'error');
    }
  }

  async function saveInstructions() {
    try {
      await apiRequest('/api/instructions', { file: instrFile.trim(), text: instrText });
      onNotify('System instructions saved', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to save instructions', 'error');
    }
  }

  function loadProfileIntoForm(p: SSHProfile) {
    setSSHForm({
      name: p.name,
      host: p.host,
      port: String(p.port ?? 22),
      user: p.user ?? 'root',
      key_path: p.key_path ?? '',
      passphrase: '',
      password: '',
      default_cwd: p.default_cwd ?? '',
      tags: p.tags ?? '',
      allow_sudo: Boolean(p.allow_sudo),
      clear_passphrase: false,
      clear_password: false,
      insecure_host_key: Boolean(p.insecure_host_key),
      description: p.description ?? '',
      editingExisting: true,
      has_passphrase: Boolean(p.has_passphrase),
      has_password: Boolean(p.has_password),
    });
  }

  async function saveSSHProfile() {
    if (sshValidationError) {
      onNotify(sshValidationError, 'error');
      return;
    }
    try {
      const payload: Record<string, unknown> = {
        name: sshForm.name.trim(),
        host: sshForm.host.trim(),
        port: Number(sshForm.port) || 22,
        user: sshForm.user.trim() || 'root',
        key_path: sshForm.key_path.trim(),
        default_cwd: sshForm.default_cwd.trim(),
        tags: sshForm.tags.trim(),
        allow_sudo: sshForm.allow_sudo,
        insecure_host_key: sshForm.insecure_host_key,
        description: sshForm.description.trim(),
        clear_passphrase: sshForm.clear_passphrase,
        clear_password: sshForm.clear_password,
      };
      if (sshForm.passphrase) payload.passphrase = sshForm.passphrase;
      if (sshForm.password) payload.password = sshForm.password;

      await apiRequest('/api/ssh/profiles', payload);
      onNotify(`Saved SSH profile "${sshForm.name.trim()}"`, 'ok');
      setSSHForm(EMPTY_SSH_FORM);
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to save SSH profile', 'error');
    }
  }

  async function deleteSSHProfile(name: string) {
    try {
      await apiRequest(`/api/ssh/profiles/${encodeURIComponent(name)}`, undefined, 'DELETE');
      onNotify(`Deleted SSH profile "${name}"`, 'ok');
      if (sshForm.name === name) setSSHForm(EMPTY_SSH_FORM);
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Delete failed', 'error');
    }
  }

  async function testSSHProfile(name: string) {
    setSSHBusy(`test:${name}`);
    try {
      const res = await apiRequest<SSHTestResult>('/api/ssh/test', { profile: name });
      setSSHDiag(res);
      setSSHStatusMap((prev) => ({ ...prev, [name]: res }));
      onNotify(res.ok ? `SSH ${name} OK (${res.dial_ms}ms)` : `SSH ${name} failed`, res.ok ? 'ok' : 'error');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'SSH test failed', 'error');
    } finally {
      setSSHBusy('');
    }
  }

  async function testAllSSHProfiles() {
    const profiles = state.settings.ssh_profiles ?? [];
    if (profiles.length === 0) return;
    setSSHBusy('test-all');
    let okCount = 0;
    try {
      for (const p of profiles) {
        try {
          const res = await apiRequest<SSHTestResult>('/api/ssh/test', { profile: p.name });
          setSSHStatusMap((prev) => ({ ...prev, [p.name]: res }));
          if (res.ok) okCount++;
        } catch {
          // Continue remaining profiles
        }
      }
      onNotify(`Tested ${profiles.length} SSH profile(s): ${okCount} reachable`, okCount === profiles.length ? 'ok' : 'info');
    } finally {
      setSSHBusy('');
    }
  }

  async function trustSSHHost(name: string) {
    setSSHBusy(`trust:${name}`);
    try {
      const res = await apiRequest<SSHTestResult>('/api/ssh/trust', { profile: name });
      setSSHDiag(res);
      setSSHStatusMap((prev) => ({ ...prev, [name]: res }));
      onNotify(`Pinned host key for "${name}"`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Host key trust failed', 'error');
    } finally {
      setSSHBusy('');
    }
  }

  const tabs: Array<{ id: SettingsTab; label: string; icon: typeof Shield; badge?: string }> = [
    { id: 'general', label: 'Workspace & Security', icon: Shield },
    { id: 'runtime', label: 'Runtime & Config', icon: Sliders, badge: limitsDirty ? '•' : undefined },
    { id: 'instructions', label: 'AI Instructions', icon: FileText, badge: instrDirty ? '•' : undefined },
    { id: 'ssh', label: 'SSH Profiles', icon: KeyRound, badge: String(state.settings.ssh_profiles?.length ?? 0) },
  ];

  return (
    <div className="space-y-5">
      <div
        className="flex flex-wrap items-center gap-1.5 rounded-xl border p-2"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        {tabs.map(({ id, label, icon: Icon, badge }) => {
          const active = tab === id;
          return (
            <button
              key={id}
              type="button"
              onClick={() => setTab(id)}
              className="flex items-center gap-2 rounded-lg border px-3.5 py-2 text-xs font-semibold transition cursor-pointer"
              style={{
                backgroundColor: active ? 'rgba(56,189,248,0.14)' : 'transparent',
                borderColor: active ? 'var(--accent)' : 'transparent',
                color: active ? 'var(--accent)' : 'var(--text-secondary)',
              }}
            >
              <Icon className="h-3.5 w-3.5" />
              <span>{label}</span>
              {badge && (
                <span className="rounded-full bg-sky-500/20 px-1.5 py-0.5 font-mono-code text-[10px] text-sky-300">
                  {badge}
                </span>
              )}
            </button>
          );
        })}
      </div>

      {tab === 'general' && (
        <section
          className="rounded-xl border p-5 space-y-5"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div>
            <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Active Workspace Root
            </h2>
            <div className="flex flex-wrap gap-2">
              <input
                value={projectPath}
                onChange={(e) => setProjectPath(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void saveProject(projectPath);
                }}
                className="font-mono-code min-w-[240px] flex-1 rounded-lg border px-3 py-2 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
              <button
                type="button"
                onClick={() => void saveProject(projectPath)}
                className="rounded-lg bg-sky-600 px-3.5 py-2 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
              >
                Switch
              </button>
              <button
                type="button"
                disabled={picking}
                onClick={() => void browseFolder()}
                className="flex items-center gap-1.5 rounded-lg border px-3.5 py-2 text-xs font-medium disabled:opacity-50 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <FolderOpen className="h-3.5 w-3.5" /> {picking ? 'Picking...' : 'Browse'}
              </button>
            </div>

            {state.settings.recent_projects.length > 0 && (
              <div className="mt-3">
                <div className="mb-1.5 text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                  Recent Workspaces
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {state.settings.recent_projects.slice(0, 8).map((p) => (
                    <button
                      key={p}
                      type="button"
                      onClick={() => void saveProject(p)}
                      className="max-w-full truncate rounded-md border px-2.5 py-1 font-mono-code text-[11px] hover:opacity-85 cursor-pointer"
                      style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                      title={p}
                    >
                      {p}
                    </button>
                  ))}
                </div>
              </div>
            )}
          </div>

          <div className="divide-y border-t pt-2" style={{ borderColor: 'var(--border-subtle)' }}>
            <label className="flex items-center justify-between gap-4 py-3.5 cursor-pointer">
              <div>
                <div className="text-sm font-medium">Strict Folder Jail</div>
                <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
                  Restrict file reads, writes, and searches strictly inside the active workspace directory.
                </div>
              </div>
              <input
                type="checkbox"
                checked={state.settings.folder_jail}
                onChange={(e) =>
                  void updateToggle(
                    { folder_jail: e.target.checked },
                    `Folder jail ${e.target.checked ? 'enabled' : 'disabled'}`,
                  )
                }
                className="h-4 w-4 accent-sky-500"
              />
            </label>

            <label className="flex items-center justify-between gap-4 py-3.5 cursor-pointer">
              <div>
                <div className="text-sm font-medium">Protect Data Directory (~/.cleanrelay)</div>
                <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
                  Prevent AI tools from reading or modifying auth tokens, JSONL history, or known_hosts.
                </div>
              </div>
              <input
                type="checkbox"
                checked={state.settings.protect_data_dir ?? true}
                onChange={(e) =>
                  void updateToggle(
                    { protect_data_dir: e.target.checked },
                    `Data directory protection ${e.target.checked ? 'enabled' : 'disabled'}`,
                  )
                }
                className="h-4 w-4 accent-sky-500"
              />
            </label>

            <label className="flex items-center justify-between gap-4 py-3.5 cursor-pointer">
              <div>
                <div className="text-sm font-medium text-amber-300">Allow Elevated Execution (sudo -n)</div>
                <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
                  Explicit opt-in: lets AI run privileged commands when elevated=true without password prompts.
                </div>
              </div>
              <input
                type="checkbox"
                checked={Boolean(state.settings.allow_sudo)}
                onChange={(e) =>
                  void updateToggle(
                    { allow_sudo: e.target.checked },
                    `Allow sudo ${e.target.checked ? 'ENABLED (privileged exec allowed)' : 'disabled'}`,
                    e.target.checked ? 'info' : 'ok',
                  )
                }
                className="h-4 w-4 accent-amber-500"
              />
            </label>
          </div>
        </section>
      )}

      {tab === 'runtime' && (
        <section
          className="rounded-xl border p-5 space-y-5"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div>
            <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Live Runtime Limits
            </h2>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <label className="text-xs">
                <span style={{ color: 'var(--text-muted)' }}>Approval Timeout (10–3600s)</span>
                <input
                  type="number"
                  min={10}
                  max={3600}
                  value={approvalSec}
                  onChange={(e) => setApprovalSec(e.target.value)}
                  className="font-mono-code mt-1.5 w-full rounded-lg border px-3 py-2 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                />
              </label>
              <label className="text-xs">
                <span style={{ color: 'var(--text-muted)' }}>Max Concurrency (1–64)</span>
                <input
                  type="number"
                  min={1}
                  max={64}
                  value={maxConc}
                  onChange={(e) => setMaxConc(e.target.value)}
                  className="font-mono-code mt-1.5 w-full rounded-lg border px-3 py-2 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                />
              </label>
              <label className="text-xs">
                <span style={{ color: 'var(--text-muted)' }}>Max Output Chars (4K–500K)</span>
                <input
                  type="number"
                  min={4000}
                  max={500000}
                  step={1000}
                  value={maxOut}
                  onChange={(e) => setMaxOut(e.target.value)}
                  className="font-mono-code mt-1.5 w-full rounded-lg border px-3 py-2 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                />
              </label>
            </div>
            {limitsError && <div className="mt-2 text-xs text-red-400">{limitsError}</div>}
          </div>

          <div
            className="flex flex-wrap items-center justify-between gap-3 border-t pt-4"
            style={{ borderColor: 'var(--border-subtle)' }}
          >
            <div className="font-mono-code text-xs" style={{ color: 'var(--text-muted)' }}>
              Cache Cap: {state.settings.cache_mb} MB · Max File: {formatBytes(state.settings.max_file_size_bytes)}
              {state.connection_modes.config_ini_path ? ` · INI: ${state.connection_modes.config_ini_path}` : ''}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={rotatingTok}
                onClick={() => void rotateMasterToken()}
                className="flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs font-semibold text-amber-300 hover:bg-amber-500/20 disabled:opacity-40 cursor-pointer"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${rotatingTok ? 'animate-spin' : ''}`} /> Rotate Master Token
              </button>
              <button
                type="button"
                onClick={() => void loadConfigINI()}
                className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
              >
                <FileCode className="h-3.5 w-3.5" /> {iniPreview ? 'Hide Effective INI' : 'Inspect Effective INI'}
              </button>
              <button
                type="button"
                disabled={!limitsDirty || Boolean(limitsError)}
                onClick={() => void saveRuntimeLimits()}
                className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
              >
                <Save className="h-3.5 w-3.5" /> Save Limits
              </button>
            </div>
          </div>

          {iniPreview && (
            <div className="space-y-2">
              <div className="flex items-center justify-between text-xs">
                <span className="font-semibold" style={{ color: 'var(--text-secondary)' }}>Effective Active INI</span>
                <button
                  type="button"
                  onClick={() =>
                    void copyToClipboard(iniPreview).then((ok) =>
                      onNotify(ok ? 'INI config copied' : 'Clipboard unavailable', ok ? 'ok' : 'error'),
                    )
                  }
                  className="inline-flex items-center gap-1 text-sky-400 hover:underline cursor-pointer"
                >
                  <Copy className="h-3.5 w-3.5" /> Copy INI
                </button>
              </div>
              <pre
                className="font-mono-code max-h-80 overflow-auto rounded-lg border p-3.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              >
                {iniPreview}
              </pre>
            </div>
          )}
        </section>
      )}

      {tab === 'instructions' && (
        <section
          className="rounded-xl border p-5 space-y-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
                Custom System Instructions
              </h2>
              <p className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
                Injected once per MCP session and re-injected automatically whenever edited. Active length:{' '}
                <strong className="font-mono-code">{state.instructions_chars}</strong> chars.
              </p>
            </div>
            <button
              type="button"
              disabled={!instrDirty}
              onClick={() => void saveInstructions()}
              className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
            >
              <Save className="h-3.5 w-3.5" /> Save Instructions
            </button>
          </div>

          <label className="block text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Instructions File Path (optional, relative to workspace or absolute)</span>
            <input
              value={instrFile}
              onChange={(e) => setInstrFile(e.target.value)}
              placeholder="e.g. GEMINI.md"
              className="font-mono-code mt-1.5 w-full rounded-lg border px-3 py-2 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="block text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Additional Custom Instructions Text</span>
            <textarea
              rows={7}
              value={instrText}
              onChange={(e) => setInstrText(e.target.value)}
              placeholder="Always run make audit and go test -race before reporting completion..."
              className="font-mono-code mt-1.5 w-full rounded-lg border p-3 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          {state.instructions_err && (
            <div className="rounded-lg border border-red-500/35 bg-red-500/10 px-3 py-2 text-xs text-red-300">
              Instructions file error: {state.instructions_err}
            </div>
          )}
        </section>
      )}

      {tab === 'ssh' && (
        <section
          className="rounded-xl border p-5 space-y-5"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <KeyRound className="h-4 w-4 text-sky-400" />
              <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
                Saved SSH Profiles ({state.settings.ssh_profiles?.length ?? 0})
              </h2>
            </div>
            <div className="flex items-center gap-2">
              {(state.settings.ssh_profiles?.length ?? 0) > 0 && (
                <button
                  type="button"
                  disabled={sshBusy !== ''}
                  onClick={() => void testAllSSHProfiles()}
                  className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-40 cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
                >
                  <Zap className="h-3.5 w-3.5 text-amber-400" />
                  {sshBusy === 'test-all' ? 'Testing Fleet...' : 'Test All Profiles'}
                </button>
              )}
              {sshForm.editingExisting && (
                <button
                  type="button"
                  onClick={() => setSSHForm(EMPTY_SSH_FORM)}
                  className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <Plus className="h-3.5 w-3.5" /> New Profile
                </button>
              )}
            </div>
          </div>

          {(state.settings.ssh_profiles?.length ?? 0) > 0 && (
            <div className="space-y-2.5">
              {(state.settings.ssh_profiles ?? []).map((p) => {
                const probe = sshStatusMap[p.name];
                return (
                  <div
                    key={p.name}
                    className="flex flex-wrap items-center justify-between gap-3 rounded-lg border px-3.5 py-3 text-xs"
                    style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        {probe &&
                          (probe.ok ? (
                            <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400" />
                          ) : (
                            <XCircle className="h-3.5 w-3.5 text-red-400" />
                          ))}
                        <span className="font-mono-code font-bold text-sky-400">{p.name}</span>
                        <span className="font-mono-code">
                          {p.user}@{p.host}:{p.port ?? 22}
                        </span>
                        {probe && (
                          <span
                            className={`rounded px-1.5 py-0.5 font-mono-code text-[10px] ${
                              probe.ok ? 'bg-emerald-500/15 text-emerald-400' : 'bg-red-500/15 text-red-300'
                            }`}
                          >
                            {probe.ok ? `${probe.dial_ms}ms · ${probe.auth_used || 'ok'}` : 'unreachable'}
                          </span>
                        )}
                        {p.allow_sudo && (
                          <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-bold text-amber-300">
                            sudo
                          </span>
                        )}
                        {p.insecure_host_key && (
                          <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-300">
                            skip host-key
                          </span>
                        )}
                      </div>
                      {(p.description || p.key_path || p.default_cwd) && (
                        <div className="mt-1 truncate" style={{ color: 'var(--text-muted)' }}>
                          {[p.description, p.key_path, p.default_cwd ? `cwd:${p.default_cwd}` : '']
                            .filter(Boolean)
                            .join(' · ')}
                        </div>
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-1.5">
                      <button
                        type="button"
                        disabled={sshBusy !== ''}
                        onClick={() => void trustSSHHost(p.name)}
                        className="flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs disabled:opacity-50 cursor-pointer"
                        style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                      >
                        <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
                        {sshBusy === `trust:${p.name}` ? 'Pinning...' : 'Trust Key'}
                      </button>
                      <button
                        type="button"
                        disabled={sshBusy !== ''}
                        onClick={() => void testSSHProfile(p.name)}
                        className="flex items-center gap-1 rounded-lg border px-2.5 py-1 text-xs disabled:opacity-50 cursor-pointer"
                        style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                      >
                        <Zap className="h-3.5 w-3.5 text-amber-400" />
                        {sshBusy === `test:${p.name}` ? 'Testing...' : 'Test'}
                      </button>
                      <button
                        type="button"
                        onClick={() => loadProfileIntoForm(p)}
                        className="rounded-lg border px-2.5 py-1 text-xs cursor-pointer"
                        style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                      >
                        Edit
                      </button>
                      <button
                        type="button"
                        onClick={() => void deleteSSHProfile(p.name)}
                        className="rounded-lg border border-red-500/40 bg-red-500/10 p-1.5 text-red-400 hover:bg-red-500/20 cursor-pointer"
                        aria-label={`Delete ${p.name}`}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}

          {sshDiag && (
            <div
              className="rounded-lg border p-3.5 font-mono-code text-xs"
              style={{
                backgroundColor: sshDiag.ok ? 'rgba(34,197,94,0.08)' : 'rgba(239,68,68,0.08)',
                borderColor: sshDiag.ok ? 'rgba(34,197,94,0.4)' : 'rgba(239,68,68,0.4)',
              }}
            >
              <div>
                <strong>{sshDiag.ok ? 'SSH OK' : 'SSH ERROR'}</strong> · {sshDiag.target} ({sshDiag.dial_ms}ms)
              </div>
              {sshDiag.fingerprint && (
                <div className="mt-1">
                  Host Key ({sshDiag.key_type}): {sshDiag.fingerprint} · Trusted: {String(sshDiag.host_trusted)}
                </div>
              )}
              {sshDiag.auth_used && <div>Auth: {sshDiag.auth_used}</div>}
              {sshDiag.server_version && <div>Server: {sshDiag.server_version}</div>}
              {sshDiag.error && <div className="mt-1 text-red-300">Error: {sshDiag.error}</div>}
            </div>
          )}

          <div
            className="grid grid-cols-1 gap-3.5 rounded-xl border p-4 sm:grid-cols-2 lg:grid-cols-4"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <div className="text-xs font-semibold uppercase tracking-wider sm:col-span-2 lg:col-span-4" style={{ color: 'var(--text-secondary)' }}>
              {sshForm.editingExisting ? `Edit Profile: ${sshForm.name}` : 'Add New SSH Profile'}
            </div>

            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Profile Name</span>
              <input
                value={sshForm.name}
                disabled={sshForm.editingExisting}
                onChange={(e) => setSSHForm((f) => ({ ...f, name: e.target.value }))}
                placeholder="openwrt"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs disabled:opacity-60"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Host / IP</span>
              <input
                value={sshForm.host}
                onChange={(e) => setSSHForm((f) => ({ ...f, host: e.target.value }))}
                placeholder="192.168.1.1"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>User</span>
              <input
                value={sshForm.user}
                onChange={(e) => setSSHForm((f) => ({ ...f, user: e.target.value }))}
                placeholder="root"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Port</span>
              <input
                type="number"
                min={1}
                max={65535}
                value={sshForm.port}
                onChange={(e) => setSSHForm((f) => ({ ...f, port: e.target.value }))}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs sm:col-span-2">
              <span style={{ color: 'var(--text-muted)' }}>Private Key Path (optional)</span>
              <input
                value={sshForm.key_path}
                onChange={(e) => setSSHForm((f) => ({ ...f, key_path: e.target.value }))}
                placeholder="~/.ssh/id_ed25519"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Key Passphrase</span>
              <input
                type="password"
                value={sshForm.passphrase}
                onChange={(e) => setSSHForm((f) => ({ ...f, passphrase: e.target.value }))}
                placeholder={sshForm.has_passphrase ? 'Unchanged (stored)' : 'Optional'}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Password</span>
              <input
                type="password"
                value={sshForm.password}
                onChange={(e) => setSSHForm((f) => ({ ...f, password: e.target.value }))}
                placeholder={sshForm.has_password ? 'Unchanged (stored)' : 'Optional'}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs sm:col-span-2">
              <span style={{ color: 'var(--text-muted)' }}>Default Remote CWD (optional)</span>
              <input
                value={sshForm.default_cwd}
                onChange={(e) => setSSHForm((f) => ({ ...f, default_cwd: e.target.value }))}
                placeholder="/root or /home/user/project"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs sm:col-span-2">
              <span style={{ color: 'var(--text-muted)' }}>Tags (comma-separated, optional)</span>
              <input
                value={sshForm.tags}
                onChange={(e) => setSSHForm((f) => ({ ...f, tags: e.target.value }))}
                placeholder="router,openwrt,arm64"
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs sm:col-span-2 lg:col-span-4">
              <span style={{ color: 'var(--text-muted)' }}>Description (visible to AI)</span>
              <input
                value={sshForm.description}
                onChange={(e) => setSSHForm((f) => ({ ...f, description: e.target.value }))}
                placeholder="OpenWrt router / Ubuntu home server"
                className="mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>

            {sshValidationError && (
              <div className="text-xs text-red-400 sm:col-span-2 lg:col-span-4">{sshValidationError}</div>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 sm:col-span-2 lg:col-span-4">
              <div className="flex flex-wrap items-center gap-4 text-xs">
                <label className="flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={sshForm.allow_sudo}
                    onChange={(e) => setSSHForm((f) => ({ ...f, allow_sudo: e.target.checked }))}
                    className="accent-amber-500"
                  />
                  Allow sudo on target
                </label>
                <label className="flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={sshForm.insecure_host_key}
                    onChange={(e) => setSSHForm((f) => ({ ...f, insecure_host_key: e.target.checked }))}
                    className="accent-sky-500"
                  />
                  Skip host-key verification
                </label>
                {sshForm.has_passphrase && (
                  <label className="flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={sshForm.clear_passphrase}
                      onChange={(e) => setSSHForm((f) => ({ ...f, clear_passphrase: e.target.checked }))}
                      className="accent-red-500"
                    />
                    Clear stored passphrase
                  </label>
                )}
                {sshForm.has_password && (
                  <label className="flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={sshForm.clear_password}
                      onChange={(e) => setSSHForm((f) => ({ ...f, clear_password: e.target.checked }))}
                      className="accent-red-500"
                    />
                    Clear stored password
                  </label>
                )}
              </div>

              <button
                type="button"
                disabled={!sshForm.name.trim() || !sshForm.host.trim() || Boolean(sshValidationError)}
                onClick={() => void saveSSHProfile()}
                className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
              >
                <Save className="h-3.5 w-3.5" /> {sshForm.editingExisting ? 'Update Profile' : 'Add Profile'}
              </button>
            </div>
          </div>
        </section>
      )}
    </div>
  );
}
