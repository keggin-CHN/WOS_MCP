import type {
  ActionResult,
  APIDocsPayload,
  AuthStatusResult,
  DashboardData,
  LogEntry,
  PaperReadResult,
  SandboxFileInfo,
  SearchPageResult,
  SearchPaperItem,
  SettingsPayload,
  SnapshotResult,
} from "./types";

interface DesktopAppBinding {
  GetSnapshot(): Promise<SnapshotResult>;
  GetDashboard(rangeKey: string): Promise<DashboardData>;
  GetSettings(): Promise<SettingsPayload>;
  SaveSettings(req: SettingsPayload): Promise<ActionResult>;
  ToggleSSEServer(enable: boolean): Promise<ActionResult>;
  GetAuthStatus(verifyLive: boolean): Promise<AuthStatusResult>;
  StartLogin(service: string): Promise<ActionResult>;
  SendDynamicCode(): Promise<ActionResult>;
  SendDynamicCodeWithPhone(phone: string): Promise<ActionResult>;
  SubmitDynamicCode(code: string): Promise<ActionResult>;
  RefreshCaptcha(): Promise<ActionResult>;
  SubmitCaptcha(code: string): Promise<ActionResult>;
  SubmitDeviceTrust(trust: boolean): Promise<ActionResult>;
  PickFreePortAndRestartSSE(): Promise<ActionResult>;
  CancelChallenge(): Promise<ActionResult>;
  LogoutClearSessions(): Promise<ActionResult>;
  ListPapers(subfolder: string): Promise<SandboxFileInfo[]>;
  ReadPaperPreview(
    relPath: string,
    startPage: number,
    endPage: number,
    maxChars: number
  ): Promise<PaperReadResult>;
  OpenPaperFile(relPath: string): Promise<ActionResult>;
  OpenDownloadFolder(): Promise<ActionResult>;
  OpenLogFile(): Promise<ActionResult>;
  SearchPapers(
    source: string,
    query: string,
    searchType: string,
    limit: number
  ): Promise<SearchPaperItem[]>;
  SearchPapersPage(
    source: string,
    query: string,
    searchType: string,
    page: number,
    pageSize: number
  ): Promise<SearchPageResult>;
  DownloadPaperUI(
    source: string,
    urlStr: string,
    title: string,
    doiOrID: string,
    subfolder: string
  ): Promise<ActionResult>;
  GetLogs(limit: number): Promise<LogEntry[]>;
  ClearLogs(): Promise<void>;
  GetMCPConfigs(): Promise<Record<string, string>>;
  GetAPIDocs(): Promise<APIDocsPayload>;
}

declare global {
  interface Window {
    go?: {
      main?: {
        DesktopApp?: DesktopAppBinding;
      };
    };
    runtime?: {
      EventsOn(eventName: string, callback: (...data: unknown[]) => void): () => void;
    };
  }
}

export function getApp(): DesktopAppBinding {
  const api = window.go?.main?.DesktopApp;
  if (!api) {
    throw new Error("未检测到 Wails 原生桌面桥接，请通过编译后的原生客户端窗口启动。");
  }
  return api;
}

export function hasNativeBridge(): boolean {
  return Boolean(window.go?.main?.DesktopApp);
}

export function onEvent<T = unknown>(name: string, cb: (payload: T) => void): () => void {
  if (!window.runtime?.EventsOn) {
    return () => {};
  }
  return window.runtime.EventsOn(name, (data: unknown) => cb(data as T));
}
