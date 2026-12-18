export type PermissionMode = 'yolo' | 'permission' | 'readonly';
export type LogLevel = 'trace' | 'debug' | 'info' | 'warn' | 'error';

export interface SafetyPolicy {
  enabled: boolean;
  block_destructive: boolean;
  block_system_paths: boolean;
  block_credentials: boolean;
  escalate_high_risk: boolean;
  strict_git: boolean;
}

export interface IndexedPath {
  path: string;
  enabled: boolean;
  watch: boolean;
  exclude_globs?: string[];
  max_depth?: number;
}

export interface SSHProfile {
  name: string;
  host: string;
  port?: number;
  user?: string;
  key_path?: string;
  passphrase?: string;
  password?: string;
  has_passphrase?: boolean;
  has_password?: boolean;
  default_cwd?: string;
  tags?: string;
  allow_sudo?: boolean;
  connect_timeout_sec?: number;
  insecure_host_key?: boolean;
  description?: string;
  cache_enabled?: boolean;
  cache_ttl_sec?: number;
  indexed_paths?: IndexedPath[];
  exclude_globs?: string[];
}

export interface SSHTestResult {
  ok: boolean;
  target: string;
  profile?: string;
  dial_ms: number;
  server_version?: string;
  fingerprint?: string;
  key_type?: string;
  host_trusted: boolean;
  auth_used?: string;
  error?: string;
}

export interface Settings {
  mode: PermissionMode;
  project_root: string;
  recent_projects: string[];
  folder_jail: boolean;
  protect_data_dir?: boolean;
  allow_sudo?: boolean;
  sudo_command?: string;
  cache_mb: number;
  indexed_paths?: IndexedPath[];
  max_concurrency: number;
  max_file_size_bytes: number;
  max_output_chars: number;
  approval_timeout_sec: number;
  log_level: LogLevel;
  log_max_entries?: number;
  cf_token?: string;
  cf_bin?: string;
  safety: SafetyPolicy;
  ssh_profiles?: SSHProfile[];
  system_instructions_file?: string;
  system_instructions_text?: string;
}

export interface AccessInfo {
  port: number;
  lan: boolean;
  dual_stack: boolean;
  hostname?: string;
  primary_url?: string;
  ipv4_urls?: string[];
  ipv6_urls?: string[];
}

export interface ConnectionModes {
  port: number;
  loopback_url: string;
  local_mcp_url: string;
  lan_enabled: boolean;
  lan_url: string;
  dual_stack?: boolean;
  hostname?: string;
  access?: AccessInfo;
  stdio_enabled: boolean;
  tunnel_provider: string;
  tunnel_mode: string;
  tunnel_status: string;
  config_ini_path: string;
  sse_subscribers: number;
}

export interface StaticInfo {
  hostname: string;
  os: string;
  platform?: string;
  platform_version?: string;
  kernel?: string;
  arch: string;
  cpu_model?: string;
  cores: number;
  threads: number;
}

export interface DiskSummary {
  mount: string;
  fs_type?: string;
  kind?: string;
  total_gb: number;
  used_gb: number;
  free_gb: number;
  used_pct: number;
}

export interface NetSummary {
  name: string;
  up: boolean;
  ipv4: boolean;
  ipv6: boolean;
  rx_bytes: number;
  tx_bytes: number;
  rx_kbps: number;
  tx_kbps: number;
  packets_recv: number;
  packets_sent: number;
  err_in: number;
  err_out: number;
}

export interface HostSnapshot {
  static: StaticInfo;
  live_at: string;
  cpu_pct: number;
  per_core_cpu?: number[];
  cpu_user_pct?: number;
  cpu_system_pct?: number;
  cpu_iowait_pct?: number;
  cpu_idle_pct?: number;
  load_1: number;
  load_5: number;
  load_15: number;
  mem_total_mb: number;
  mem_used_mb: number;
  mem_avail_mb: number;
  mem_cached_mb?: number;
  mem_buffers_mb?: number;
  mem_pct: number;
  swap_total_mb: number;
  swap_used_mb: number;
  swap_pct: number;
  disk_read_kbps?: number;
  disk_write_kbps?: number;
  disk_iops?: number;
  net_rx_kbps: number;
  net_tx_kbps: number;
  procs?: number;
  temp_c?: number;
  uptime_sec: number;
  disks?: DiskSummary[];
  nets?: NetSummary[];
}

export interface RuntimeStats {
  pid: number;
  go_version: string;
  num_cpu: number;
  heap_alloc_mb: number;
  heap_inuse_mb?: number;
  stack_inuse_mb?: number;
  next_gc_mb?: number;
  total_alloc_mb?: number;
  sys_mb: number;
  rss_mb?: number;
  process_cpu_pct?: number;
  open_fds?: number;
  threads?: number;
  heap_objects: number;
  goroutines: number;
  num_gc: number;
  last_gc_pause_ms: number;
  gc_cpu_pct?: number;
}

export interface TelemetryPoint {
  ts: number;
  cpu_pct: number;
  mem_pct: number;
  heap_mb: number;
  rss_mb?: number;
  goroutines: number;
  disk_read_kbps?: number;
  disk_write_kbps?: number;
  net_rx_kbps: number;
  net_tx_kbps: number;
  calls_delta: number;
  errors_delta: number;
  avg_ms: number;
}

export interface TunnelState {
  provider: string;
  mode: string;
  status: string;
  public_url: string;
  error?: string;
  restarts: number;
  binary?: string;
}

export interface StatsSnapshot {
  total_calls: number;
  total_errors: number;
  total_blocked: number;
  total_denied: number;
  safety_blocks: number;
  uptime_sec: number;
  error_rate_pct: number;
  avg_latency_ms: number;
  total_req_bytes: number;
  total_resp_bytes: number;
  total_tokens: number;
  total_input_tokens?: number;
  total_output_tokens?: number;
  actual_input_tokens?: number;
  actual_output_tokens?: number;
  estimated_input_tokens?: number;
  estimated_output_tokens?: number;
  total_cost_usd: number;
}

export interface HotFile {
  path: string;
  hits: number;
  bytes: number;
}

export interface RootCacheStatus {
  path: string;
  enabled: boolean;
  watch: boolean;
  status: string;
  files: number;
  exclude_globs?: string[];
  max_depth?: number;
  error?: string;
}

export interface TargetCacheMetrics {
  target: string;
  mode: string;
  enabled: boolean;
  ttl_sec?: number;
  files: number;
  indexed_files: number;
  bytes_used: number;
  hits: number;
  misses: number;
  hit_rate: number;
  watched_dirs?: number;
  watch_truncated?: boolean;
  last_indexed_at?: string;
  roots?: RootCacheStatus[];
}

export interface CacheMetrics {
  files: number;
  dirs: number;
  trees: number;
  indexed_files?: number;
  watch_root?: string;
  watched_dirs?: number;
  watch_truncated?: boolean;
  last_indexed_at?: string;
  bytes_used: number;
  bytes_cap: number;
  hits: number;
  misses: number;
  hit_rate: number;
  evictions: number;
  auto_invalidations: number;
  stale_bypassed?: number;
  manual_refreshes: number;
  avg_hit_us: number;
  avg_miss_us: number;
  watcher_active: boolean;
  hot_files: HotFile[];
  targets?: TargetCacheMetrics[];
}

export interface ClientRecord {
  service?: string;
  id: string;
  name: string;
  version: string;
  protocol: string;
  transport: string;
  remote: string;
  peer_addr?: string;
  hostname?: string;
  dns_status?: string;
  ingress?: string;
  user_agent?: string;
  origin?: string;
  country?: string;
  tailscale_user?: string;
  capabilities?: string[];
  last_method?: string;
  last_tool?: string;
  first_seen: string;
  last_seen: string;
  requests: number;
  tool_calls?: number;
  errors?: number;
  avg_latency_ms?: number;
  total_req_bytes?: number;
  total_resp_bytes?: number;
}

export interface ActiveExec {
  id: string;
  target: string;
  command: string;
  dir?: string;
  elevated?: boolean;
  remote?: boolean;
  started_at: string;
}

export interface ToolDescriptor {
  name: string;
  description: string;
  mode: string;
}

export interface ToolMetric {
  name: string;
  calls: number;
  errors: number;
  avg_ms: number;
  min_ms: number;
  max_ms: number;
  last_ms: number;
  p95_ms: number;
  total_bytes: number;
  input_tokens?: number;
  output_tokens?: number;
  actual_input_tokens?: number;
  actual_output_tokens?: number;
  estimated_input_tokens?: number;
  estimated_output_tokens?: number;
}

export interface ExecSession {
  id: string;
  name?: string;
  kind: string;
  profile?: string;
  command: string;
  host?: string;
  cwd?: string;
  title?: string;
  status: string;
  shell_state?: string;
  owner?: string;
  human_locked?: boolean;
  alt_screen?: boolean;
  cols?: number;
  rows?: number;
  seq?: number;
  elevated?: boolean;
  exit_code?: number;
  started_at: string;
  last_ai_at?: string;
}

export interface TerminalSessionRecord {
  id: string;
  name?: string;
  kind: string;
  profile?: string;
  host?: string;
  command: string;
  cwd?: string;
  status: string;
  exit_code?: number;
  cols: number;
  rows: number;
  started_at: string;
  updated_at: string;
}

export interface TerminalChunkHit {
  session_id: string;
  name?: string;
  kind: string;
  profile?: string;
  command: string;
  timestamp: string;
  snippet: string;
}

export interface SettingsChangedPayload {
  settings: Settings;
  connection_modes?: ConnectionModes;
  mcp_url?: string;
  instructions_chars?: number;
  instructions_err?: string;
}

export interface HistoryStats {
  enabled: boolean;
  storage_format?: string;
  db_path: string;
  segment_files?: number;
  total_sessions: number;
  total_entries: number;
  error_entries: number;
  elevated_count: number;
  write_errors?: number;
  inbox_messages?: number;
  db_bytes: number;
}

export interface HistorySession {
  session_id: string;
  client_name: string;
  client_version: string;
  hostname: string;
  initial_cwd: string;
  created_at: string;
  last_seen_at: string;
  call_count: number;
}

export interface HistoryEntrySummary {
  id: number;
  session_id: string;
  timestamp_utc: string;
  tool_name: string;
  target: string;
  arguments_json: string;
  snippet: string;
  is_error: boolean;
  duration_ms: number;
  elevated: boolean;
  status?: string;
  decision?: string;
  error_code?: string;
  working_dir?: string;
  cache_hit?: boolean;
}

export interface HistoryEntryRecord {
  id: number;
  session_id: string;
  timestamp_utc: string;
  tool_name: string;
  target: string;
  arguments_json: string;
  output_text: string;
  is_error: boolean;
  duration_ms: number;
  elevated: boolean;
  status?: string;
  decision?: string;
  error_code?: string;
  working_dir?: string;
  cache_hit?: boolean;
}

export interface HistoryTerminalSession {
  id: string;
  name?: string;
  kind: string;
  profile?: string;
  host?: string;
  command: string;
  cwd?: string;
  status: string;
  exit_code?: number | null;
  cols: number;
  rows: number;
  started_at: string;
  updated_at: string;
}

export interface HistoryTerminalHit {
  session_id: string;
  name?: string;
  kind: string;
  profile?: string;
  command: string;
  timestamp: string;
  snippet: string;
}

export interface HistoryTerminalChunk {
  id: number;
  session_id: string;
  timestamp_utc: string;
  text: string;
}

export interface HistoryInboxRecord {
  id: string;
  text: string;
  category: string;
  priority: string;
  status: string;
  target_session?: string;
  created_at: string;
  delivered_at?: string;
  acknowledged_at?: string;
  session_id?: string;
  delivered_tool?: string;
  ack_note?: string;
}

export interface PendingRequest {
  id: string;
  audit_id: string;
  tool: string;
  target: string;
  summary: string;
  preview?: string;
  args?: string;
  created_at: string;
}

export interface ApprovalRule {
  id: string;
  tool: string;
  prefix: string;
  created_at: string;
}

export interface UsageMetrics {
  model?: string;
  input_tokens?: number;
  output_tokens?: number;
  total_tokens?: number;
  est_input_tokens?: number;
  est_output_tokens?: number;
  token_source?: 'actual' | 'estimated' | 'mixed' | string;
  cost_usd?: number;
  req_bytes?: number;
  resp_bytes?: number;
}

export interface AuditEntry {
  task_id?: string;
  model_id?: string;
  from?: string;
  descrip?: string;
  id: string;
  ts: string;
  tool: string;
  mode: string;
  decision?: string;
  session_id?: string;
  client_name?: string;
  device?: string;
  working_dir?: string;
  paths?: string[];
  target: string;
  ssh_profile?: string;
  ssh_target?: string;
  args: string;
  args_len?: number;
  args_clipped?: boolean;
  status: string;
  result?: string;
  result_len?: number;
  result_clipped?: boolean;
  error?: string;
  hint?: string;
  ms: number;
  gate_wait_ms?: number;
  exec_ms?: number;
  cache_hit?: boolean;
  usage?: UsageMetrics;
}

export interface SafetyEvent {
  ts: string;
  tool: string;
  action: string;
  rule_id: string;
  category: string;
  target: string;
  reason: string;
}

export interface LogEntry {
  seq?: number;
  ts: string;
  level: LogLevel;
  component: string;
  message: string;
  session_id?: string;
  client_name?: string;
  device?: string;
  tool?: string;
  request_id?: string;
  duration_ms?: number;
  error?: string;
  fields?: Record<string, string>;
}

export interface InboxMessage {
  id: string;
  text: string;
  category: 'instruction' | 'correction' | 'feature' | 'feedback' | string;
  priority: 'normal' | 'high' | string;
  status: 'pending' | 'delivered' | 'acknowledged' | string;
  target_session?: string;
  created_at: string;
  delivered_at?: string;
  acknowledged_at?: string;
  session_id?: string;
  delivered_tool?: string;
  ack_note?: string;
}

export interface InboxCounts {
  pending: number;
  delivered: number;
  acknowledged: number;
  total: number;
}

export interface InboxSnapshot {
  messages: InboxMessage[];
  counts: InboxCounts;
}

export interface DashboardState {
  state_ver?: string;
  version: string;
  settings: Settings;
  connection_modes: ConnectionModes;
  instructions_chars: number;
  instructions_err: string;
  platform: string;
  host_info: HostSnapshot;
  runtime: RuntimeStats;
  timeseries: TelemetryPoint[];
  restart_available: boolean;
  restart_tunnel: string;
  tunnel: TunnelState;
  mcp_url: string;
  stats: StatsSnapshot;
  history_stats?: HistoryStats;
  inbox?: InboxSnapshot;
  cache: CacheMetrics;
  clients: ClientRecord[];
  tools: ToolDescriptor[];
  tool_metrics: ToolMetric[];
  sessions: number;
  execs: ExecSession[];
  active_execs?: ActiveExec[];
  pending: PendingRequest[];
  approval_rules?: ApprovalRule[];
  audit: AuditEntry[];
  safety_events: SafetyEvent[];
  logs: LogEntry[];
}

export interface LiveTickPayload {
  host_info: HostSnapshot;
  runtime: RuntimeStats;
  sample: TelemetryPoint;
  stats: StatsSnapshot;
  history_stats?: HistoryStats;
  cache: CacheMetrics;
  sessions: number;
  sse_subscribers: number;
}

export type NavTab =
  | 'overview'
  | 'clients'
  | 'terminal'
  | 'guidance'
  | 'approvals'
  | 'activity'
  | 'history'
  | 'system'
  | 'logs'
  | 'settings';
