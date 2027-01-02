export type DateRange = "7d" | "30d" | "90d" | "1y";
export type SortDir = "asc" | "desc";
export type NavTab = "dashboard" | "auth" | "papers" | "search" | "logs" | "docs" | "settings";

export interface AuthChallenge {
  id: string;
  service: "wos" | "cnki" | "all";
  kind: "none" | "dynamic_code" | "captcha" | "device_trust";
  message: string;
  execution?: string;
  captcha_image?: string;
  dynamic_sent: boolean;
  dynamic_hint?: string;
  code_field?: string;
  event_id?: string;
  phone?: string;
  need_phone_input?: boolean;
  send_url?: string;
  page_url?: string;
  updated_at: string;
}

export interface ServiceStatus {
  name: string;
  logged_in: boolean;
  valid: boolean;
  token_hint: string;
  last_auth: string;
  cookie_count: number;
}

export interface AuthStatusResult {
  username: string;
  has_password: boolean;
  wos: ServiceStatus;
  cnki: ServiceStatus;
  paused_reason?: string;
  challenge?: AuthChallenge | null;
}

export interface SnapshotResult {
  sse_running: boolean;
  sse_addr: string;
  sse_url: string;
  sse_error?: string;
  sse_port_in_use?: boolean;
  auth: AuthStatusResult;
  paper_count: number;
  paper_size_text: string;
  paper_bytes: number;
  version: string;
}

export interface ChartDatum {
  label: string;
  range?: string;
  value: number;
}

export interface ActivityEntry {
  id: string;
  timestamp: string;
  unix_ms: number;
  type: string;
  service: string;
  title: string;
  detail: string;
  duration_ms: number;
  status: "ok" | "pending" | "error";
}

export interface DashboardData {
  range: DateRange;
  total_requests: number;
  total_searches: number;
  total_downloads: number;
  success_rate: number;
  bar_data: ChartDatum[];
  line_data: ChartDatum[];
  peak: number;
  average: number;
  low: number;
  recent_entries: ActivityEntry[];
}

export interface SettingsPayload {
  username: string;
  password: string;
  has_password: boolean;
  port: number;
  listen_public: boolean;
  restrict_local_pdf: boolean;
  api_token: string;
  has_api_token: boolean;
  clear_api_token?: boolean;
  download_path: string;
  local_pdf_roots: string[];
  unpaywall_email: string;
  config_path: string;
  download_abs_dir: string;
  log_file_path: string;
}

export interface ActionResult {
  ok: boolean;
  message: string;
  mobile?: string;
  challenge?: AuthChallenge | null;
}

export interface SandboxFileInfo {
  name: string;
  relative_path: string;
  size_bytes: number;
  size_human: string;
  mod_time: string;
  is_dir: boolean;
}

export interface SearchPaperItem {
  title: string;
  authors: string;
  source: string;
  date: string;
  doi: string;
  wos_id: string;
  url: string;
  abstract: string;
}

export interface SearchPageResult {
  items: SearchPaperItem[];
  total: number;
  page: number;
  page_size: number;
  total_pages: number;
  has_more: boolean;
}

export interface LogEntry {
  id: number;
  timestamp: string;
  level: "INFO" | "WARN" | "ERROR";
  message: string;
}

export interface PaperPage {
  page_number: number;
  text: string;
  char_start?: number;
  char_end?: number;
}

export interface ProtocolEndpoint {
  id: string;
  name: string;
  protocol: string;
  method: string;
  url: string;
  description: string;
  recommended?: boolean;
}

export interface ToolParamDoc {
  name: string;
  type: string;
  required: boolean;
  description: string;
  default?: string;
}

export interface ToolDoc {
  name: string;
  description: string;
  params: ToolParamDoc[];
}

export interface ResourceDoc {
  uri: string;
  name: string;
  mime_type: string;
  description?: string;
}

export interface APIDocsPayload {
  app_name: string;
  server_name: string;
  version: string;
  base_url: string;
  listen_addr: string;
  executable: string;
  protocols: ProtocolEndpoint[];
  tools: ToolDoc[];
  resources: ResourceDoc[];
  configs: Record<string, string>;
  examples: Record<string, string>;
  cli_flags: string[];
  full_markdown: string;
}

export interface PaperReadResult {
  file_path: string;
  format: string;
  total_pages?: number;
  total_chars: number;
  returned_chars: number;
  has_more: boolean;
  pages?: PaperPage[];
  content?: string;
  text?: string;
  pages_without_text?: number[];
}
