import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Bell,
  BookOpen,
  Calendar,
  CheckCircle2,
  ChevronRight,
  Copy,
  Download,
  Eye,
  EyeOff,
  FileCode2,
  FileText,
  FolderOpen,
  Globe,
  LayoutDashboard,
  Loader2,
  LogOut,
  Menu,
  Play,
  RefreshCw,
  Save,
  Search,
  Server,
  Settings,
  ShieldCheck,
  Square,
  Terminal,
  Trash2,
  X,
  Zap,
} from "lucide-react";
import { getApp, hasNativeBridge, onEvent } from "./api";
import { ApiDocsPanel } from "./components/ApiDocsPanel";
import { AreaChart } from "./components/AreaChart";
import { AuthChallengeModal } from "./components/AuthChallengeModal";
import type {
  ActivityEntry,
  APIDocsPayload,
  AuthChallenge,
  DashboardData,
  DateRange,
  LogEntry,
  NavTab,
  PaperReadResult,
  SandboxFileInfo,
  SearchPaperItem,
  SettingsPayload,
  SnapshotResult,
  SortDir,
} from "./types";

const DATE_RANGE_LABELS: Record<DateRange, string> = {
  "7d": "近 7 天",
  "30d": "近 30 天",
  "90d": "近 90 天",
  "1y": "近 12 个月",
};

const NAV_ITEMS: { id: NavTab; label: string; subtitle: string; icon: React.ElementType }[] = [
  { id: "dashboard", label: "概览仪表盘", subtitle: "本地 MCP 服务与文献调用实时统计", icon: LayoutDashboard },
  { id: "auth", label: "统一认证", subtitle: "NJFU CAS · 新设备信任 · 动态码二次验证", icon: ShieldCheck },
  { id: "papers", label: "文献库", subtitle: "download 沙盒已下载 PDF 管理与分页预览", icon: FolderOpen },
  { id: "search", label: "检索下载", subtitle: "直连知网 / Web of Science 检索与下载", icon: Search },
  { id: "logs", label: "运行日志", subtitle: "实时协议与会话诊断流", icon: Terminal },
  { id: "docs", label: "接口文档", subtitle: "多协议接入、REST/JSON-RPC/MCP 工具与参数说明", icon: FileCode2 },
  { id: "settings", label: "服务设置", subtitle: "监听端口、沙盒策略与客户端配置", icon: Settings },
];

function statusBadge(status: ActivityEntry["status"]) {
  switch (status) {
    case "ok":
      return {
        label: "成功",
        cls: "bg-emerald-500/15 text-emerald-300 border border-emerald-400/30",
      };
    case "error":
      return {
        label: "失败",
        cls: "bg-rose-500/15 text-rose-300 border border-rose-400/30",
      };
    case "pending":
      return {
        label: "待验证",
        cls: "bg-amber-500/15 text-amber-300 border border-amber-400/30",
      };
  }
}

export default function App() {
  const [sidebarOpen, setSidebarOpen] = useState(true);
  const [activeTab, setActiveTab] = useState<NavTab>("dashboard");
  const [dateRange, setDateRange] = useState<DateRange>("7d");
  const [dateDropdownOpen, setDateDropdownOpen] = useState(false);
  const [hoveredBar, setHoveredBar] = useState<number | null>(null);
  const [globalSearch, setGlobalSearch] = useState("");
  const [sortField, setSortField] = useState<keyof ActivityEntry>("unix_ms");
  const [sortDir, setSortDir] = useState<SortDir>("desc");

  const [snapshot, setSnapshot] = useState<SnapshotResult | null>(null);
  const [dashboard, setDashboard] = useState<DashboardData | null>(null);
  const [settings, setSettings] = useState<SettingsPayload | null>(null);
  const [portInput, setPortInput] = useState("5000");
  const [showPwd, setShowPwd] = useState(false);
  const [authUsername, setAuthUsername] = useState("");
  const [authPassword, setAuthPassword] = useState("");
  const [authBusy, setAuthBusy] = useState<string | null>(null);
  const [portBusy, setPortBusy] = useState(false);
  const [challenge, setChallenge] = useState<AuthChallenge | null>(null);
  const [showChallengeModal, setShowChallengeModal] = useState(false);

  const [papers, setPapers] = useState<SandboxFileInfo[]>([]);
  const [paperPreview, setPaperPreview] = useState<PaperReadResult | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewPage, setPreviewPage] = useState(1);
  const [previewPath, setPreviewPath] = useState("");
  const previewReqIdRef = useRef(0);

  const [searchSource, setSearchSource] = useState<"cnki" | "wos">("cnki");
  const [searchType, setSearchType] = useState("主题");
  const [searchQuery, setSearchQuery] = useState("");
  const [searchPage, setSearchPage] = useState(1);
  const [searchPageSize, setSearchPageSize] = useState(20);
  const [searchTotal, setSearchTotal] = useState(0);
  const [searchTotalPages, setSearchTotalPages] = useState(0);
  const [searchHasMore, setSearchHasMore] = useState(false);
  const [searchBusy, setSearchBusy] = useState(false);
  const [searchResults, setSearchResults] = useState<SearchPaperItem[]>([]);
  const [lastSearch, setLastSearch] = useState<{
    source: "cnki" | "wos";
    searchType: string;
    query: string;
    pageSize: number;
  } | null>(null);
  const [downloadingIdx, setDownloadingIdx] = useState<number | null>(null);

  const [logs, setLogs] = useState<LogEntry[]>([]);
  const [logLevelFilter, setLogLevelFilter] = useState<"ALL" | "INFO" | "WARN" | "ERROR">("ALL");
  const logEndRef = useRef<HTMLDivElement>(null);

  const [mcpConfigs, setMcpConfigs] = useState<Record<string, string>>({});
  const [apiDocs, setApiDocs] = useState<APIDocsPayload | null>(null);
  const [localRootsText, setLocalRootsText] = useState("");
  const [toast, setToast] = useState<{ text: string; ok: boolean } | null>(null);

  const showToast = useCallback((text: string, ok = true) => {
    setToast({ text, ok });
    window.setTimeout(() => {
      setToast((prev) => (prev?.text === text ? null : prev));
    }, 4200);
  }, []);

  const refreshCore = useCallback(async () => {
    if (!hasNativeBridge()) return;
    try {
      const [snap, dash, cfg, docs] = await Promise.all([
        getApp().GetSnapshot(),
        getApp().GetDashboard(dateRange),
        getApp().GetMCPConfigs(),
        getApp().GetAPIDocs(),
      ]);
      setSnapshot(snap);
      setDashboard(dash);
      setMcpConfigs(cfg);
      setApiDocs(docs);
      const nextChallenge = snap.auth.challenge || null;
      setChallenge(nextChallenge);
      if (!nextChallenge || nextChallenge.kind === "none") {
        setShowChallengeModal(false);
      }
    } catch (err) {
      showToast("刷新状态失败: " + String(err), false);
    }
  }, [dateRange, showToast]);

  const loadSettings = useCallback(async () => {
    if (!hasNativeBridge()) return;
    try {
      const s = await getApp().GetSettings();
      setSettings(s);
      setPortInput(String(s.port || 5000));
      setAuthUsername(s.username);
      setAuthPassword("");
      setLocalRootsText((s.local_pdf_roots || []).join("\n"));
    } catch (err) {
      showToast("读取设置失败: " + String(err), false);
    }
  }, [showToast]);

  const loadPapers = useCallback(async () => {
    if (!hasNativeBridge()) return;
    try {
      const list = await getApp().ListPapers("");
      setPapers(list || []);
    } catch (err) {
      showToast("读取文献列表失败: " + String(err), false);
    }
  }, [showToast]);

  const loadLogs = useCallback(async () => {
    if (!hasNativeBridge()) return;
    try {
      const list = await getApp().GetLogs(250);
      setLogs(list || []);
    } catch {
      // ignore
    }
  }, []);

  const refreshCoreRef = useRef(refreshCore);
  useEffect(() => {
    refreshCoreRef.current = refreshCore;
  }, [refreshCore]);

  useEffect(() => {
    loadSettings();
    loadPapers();
    loadLogs();
  }, [loadSettings, loadPapers, loadLogs]);

  useEffect(() => {
    refreshCore();
  }, [refreshCore]);

  useEffect(() => {
    if (!hasNativeBridge()) return;
    const offLog = onEvent<LogEntry>("app:log", (entry) => {
      if (!entry) return;
      setLogs((prev) => [...prev.slice(-499), entry]);
    });
    const offStatus = onEvent("app:status", () => {
      refreshCoreRef.current();
      loadPapers();
    });
    const offAuthUpdated = onEvent("auth:updated", () => {
      refreshCoreRef.current();
    });
    const offChallenge = onEvent<AuthChallenge | null>("auth:challenge", (ch) => {
      setChallenge(ch || null);
      if (ch && ch.kind !== "none") {
        setShowChallengeModal(true);
      } else {
        setShowChallengeModal(false);
      }
      refreshCoreRef.current();
    });
    return () => {
      offLog();
      offStatus();
      offAuthUpdated();
      offChallenge();
    };
  }, [loadPapers]);

  useEffect(() => {
    if (activeTab === "logs") {
      logEndRef.current?.scrollIntoView({ behavior: "smooth" });
    }
  }, [activeTab, logs.length]);

  useEffect(() => {
    if (activeTab === "papers") {
      loadPapers();
    } else if (activeTab === "docs") {
      refreshCoreRef.current();
    } else if (activeTab === "settings") {
      loadSettings();
    }
  }, [activeTab, loadPapers, loadSettings]);

  const barData = dashboard?.bar_data || [];
  const lineData = dashboard?.line_data || [];
  const maxBar = Math.max(...barData.map((d) => d.value), 1);

  const sortedEntries = useMemo(() => {
    const q = globalSearch.trim().toLowerCase();
    const rows = (dashboard?.recent_entries || []).filter((e) => {
      if (!q) return true;
      return (
        e.title.toLowerCase().includes(q) ||
        e.detail.toLowerCase().includes(q) ||
        e.service.toLowerCase().includes(q) ||
        e.type.toLowerCase().includes(q)
      );
    });
    return [...rows].sort((a, b) => {
      const av = a[sortField];
      const bv = b[sortField];
      if (typeof av === "number" && typeof bv === "number") {
        return sortDir === "asc" ? av - bv : bv - av;
      }
      return sortDir === "asc"
        ? String(av).localeCompare(String(bv))
        : String(bv).localeCompare(String(av));
    });
  }, [dashboard?.recent_entries, globalSearch, sortField, sortDir]);

  const filteredPapers = useMemo(() => {
    const q = globalSearch.trim().toLowerCase();
    return papers
      .filter((f) => !f.is_dir)
      .filter((f) => !q || f.name.toLowerCase().includes(q) || f.relative_path.toLowerCase().includes(q));
  }, [papers, globalSearch]);

  const filteredLogs = useMemo(() => {
    const q = globalSearch.trim().toLowerCase();
    return logs.filter((l) => {
      if (logLevelFilter !== "ALL" && l.level !== logLevelFilter) return false;
      if (q && !l.message.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [logs, logLevelFilter, globalSearch]);

  function handleSort(field: keyof ActivityEntry) {
    if (field === sortField) {
      setSortDir((prev) => (prev === "asc" ? "desc" : "asc"));
    } else {
      setSortField(field);
      setSortDir("desc");
    }
  }

  function SortIcon({ field }: { field: keyof ActivityEntry }) {
    if (field !== sortField) {
      return <ArrowUpDown className="w-3 h-3 ml-1 text-gray-600 inline" />;
    }
    return sortDir === "asc" ? (
      <ArrowUp className="w-3 h-3 ml-1 text-cyan-400 inline" />
    ) : (
      <ArrowDown className="w-3 h-3 ml-1 text-cyan-400 inline" />
    );
  }

  async function handleAutoSwitchPort() {
    setPortBusy(true);
    try {
      const res = await getApp().PickFreePortAndRestartSSE();
      showToast(res.message, res.ok);
      await loadSettings();
      await refreshCore();
    } catch (err) {
      showToast(String(err), false);
    } finally {
      setPortBusy(false);
    }
  }

  async function handleSaveCredentialsAndLogin(service: "all" | "wos" | "cnki") {
    setAuthBusy(service);
    try {
      const currentSettings = settings ?? (await getApp().GetSettings());
      if (authUsername.trim() && (authUsername.trim() !== currentSettings.username || authPassword)) {
        const saveRes = await getApp().SaveSettings({
          ...currentSettings,
          username: authUsername.trim(),
          password: authPassword,
        });
        if (!saveRes.ok) {
          showToast(saveRes.message, false);
          return;
        }
        setAuthPassword("");
        await loadSettings();
      }
      const res = await getApp().StartLogin(service);
      if (res.challenge) {
        setChallenge(res.challenge);
        setShowChallengeModal(true);
        showToast(res.message, false);
      } else {
        showToast(res.message, res.ok);
      }
      await refreshCore();
    } catch (err) {
      showToast(String(err), false);
    } finally {
      setAuthBusy(null);
    }
  }

  async function handleCheckSessionsLive() {
    setAuthBusy("check");
    try {
      const status = await getApp().GetAuthStatus(true);
      setSnapshot((prev) => (prev ? { ...prev, auth: status } : prev));
      const msg = `WoS: ${status.wos.valid ? "有效" : "已失效"} · CNKI: ${status.cnki.valid ? "有效" : "已失效"}`;
      showToast(msg, status.wos.valid || status.cnki.valid);
    } catch (err) {
      showToast(String(err), false);
    } finally {
      setAuthBusy(null);
    }
  }

  async function handleLogoutAll() {
    setAuthBusy("logout");
    try {
      const res = await getApp().LogoutClearSessions();
      setChallenge(null);
      setShowChallengeModal(false);
      showToast(res.message, res.ok);
      await refreshCore();
    } catch (err) {
      showToast(String(err), false);
    } finally {
      setAuthBusy(null);
    }
  }

  async function handleToggleSSE() {
    if (!snapshot) return;
    try {
      const res = await getApp().ToggleSSEServer(!snapshot.sse_running);
      showToast(res.message, res.ok);
      await refreshCore();
    } catch (err) {
      showToast(String(err), false);
    }
  }

  async function handlePreviewPaper(relPath: string, page = 1) {
    const reqId = ++previewReqIdRef.current;
    if (relPath !== previewPath) {
      setPaperPreview(null);
    }
    setPreviewPath(relPath);
    setPreviewPage(page);
    setPreviewLoading(true);
    try {
      const res = await getApp().ReadPaperPreview(relPath, page, page, 12000);
      if (reqId !== previewReqIdRef.current) return;
      setPaperPreview(res);
    } catch (err) {
      if (reqId !== previewReqIdRef.current) return;
      showToast("预览失败: " + String(err), false);
    } finally {
      if (reqId === previewReqIdRef.current) {
        setPreviewLoading(false);
      }
    }
  }

  async function handleSearch(targetPage = 1, overrideSize?: number, useLastParams = false) {
    const src = useLastParams && lastSearch ? lastSearch.source : searchSource;
    const st = useLastParams && lastSearch ? lastSearch.searchType : searchType;
    const q = useLastParams && lastSearch ? lastSearch.query : searchQuery.trim();
    const size = overrideSize ?? (useLastParams && lastSearch ? lastSearch.pageSize : searchPageSize);
    if (!q) {
      showToast("请输入检索词", false);
      return;
    }
    setSearchBusy(true);
    try {
      const res = await getApp().SearchPapersPage(src, q, st, targetPage, size);
      setSearchResults(res?.items || []);
      setSearchPage(res?.page || targetPage);
      setSearchTotal(res?.total || 0);
      setSearchTotalPages(res?.total_pages || 0);
      setSearchHasMore(Boolean(res?.has_more));
      setLastSearch({ source: src, searchType: st, query: q, pageSize: size });
      const summary =
        res?.total && res.total > 0
          ? `共命中 ${res.total.toLocaleString()} 条，第 ${res.page} 页返回 ${(res.items || []).length} 条`
          : `第 ${res?.page || targetPage} 页返回 ${(res?.items || []).length} 条结果`;
      showToast(summary, true);
      await refreshCore();
    } catch (err) {
      showToast("检索失败: " + String(err), false);
    } finally {
      setSearchBusy(false);
    }
  }

  async function handleDownloadItem(item: SearchPaperItem, idx: number) {
    setDownloadingIdx(idx);
    try {
      const effectiveSource = lastSearch?.source ?? searchSource;
      const res = await getApp().DownloadPaperUI(
        effectiveSource,
        item.url,
        item.title,
        item.doi || item.wos_id,
        ""
      );
      showToast(res.message, res.ok);
      await refreshCore();
      await loadPapers();
    } catch (err) {
      showToast(String(err), false);
    } finally {
      setDownloadingIdx(null);
    }
  }

  async function handleSaveSettings(e: React.FormEvent) {
    e.preventDefault();
    if (!settings) return;
    const parsedPort = Number(portInput.trim());
    if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      showToast("端口必须在 1 到 65535 之间", false);
      return;
    }
    try {
      const roots = localRootsText
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean);
      const res = await getApp().SaveSettings({
        ...settings,
        port: parsedPort,
        local_pdf_roots: roots,
      });
      showToast(res.message, res.ok);
      setSettings((prev) => (prev ? { ...prev, port: parsedPort, password: "", api_token: "", clear_api_token: false } : prev));
      await loadSettings();
      await refreshCore();
    } catch (err) {
      showToast(String(err), false);
    }
  }

  async function copyText(text: string, label: string) {
    if (!text) {
      showToast("暂无可复制内容", false);
      return;
    }
    try {
      await navigator.clipboard.writeText(text);
      showToast(`已复制${label}`, true);
      return;
    } catch {
      try {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.left = "-9999px";
        document.body.appendChild(ta);
        ta.focus();
        ta.select();
        const ok = document.execCommand("copy");
        document.body.removeChild(ta);
        if (ok) {
          showToast(`已复制${label}`, true);
          return;
        }
      } catch {
        // ignore fallback error
      }
      showToast("复制失败，请手动选择复制", false);
    }
  }

  const currentNav = NAV_ITEMS.find((n) => n.id === activeTab)!;
  const auth = snapshot?.auth;
  const needsAuthAttention = Boolean(challenge && challenge.kind !== "none");
  const portLabel = snapshot?.sse_addr?.split(":").pop() || "5000";

  const kpiCards: {
    label: string;
    value: string;
    sub: string;
    positive: boolean;
    icon: React.ElementType;
    iconCls: string;
    targetTab: NavTab;
  }[] = [
    {
      label: "多协议服务",
      value: snapshot?.sse_running ? "运行中" : snapshot?.sse_port_in_use ? "端口冲突" : "已停止",
      sub: snapshot?.sse_addr ? `MCP · SSE · JSON-RPC · REST` : "未启动",
      positive: Boolean(snapshot?.sse_running),
      icon: Server,
      iconCls: snapshot?.sse_running
        ? "bg-emerald-500/15 border-emerald-400/30 text-emerald-300"
        : "bg-rose-500/15 border-rose-400/30 text-rose-300",
      targetTab: "settings",
    },
    {
      label: "Web of Science",
      value: auth?.wos.logged_in ? "已就绪" : "未登录",
      sub: auth?.wos.token_hint ? `SID ${auth.wos.token_hint}` : auth?.wos.last_auth || "点击前往统一认证",
      positive: Boolean(auth?.wos.logged_in && auth?.wos.valid),
      icon: Globe,
      iconCls: "bg-blue-500/15 border-blue-400/30 text-blue-300",
      targetTab: "auth",
    },
    {
      label: "CNKI 中国知网",
      value: auth?.cnki.logged_in ? "已就绪" : "未登录",
      sub: auth?.cnki.token_hint ? `LID ${auth.cnki.token_hint}` : auth?.cnki.last_auth || "点击前往统一认证",
      positive: Boolean(auth?.cnki.logged_in && auth?.cnki.valid),
      icon: BookOpen,
      iconCls: "bg-cyan-500/15 border-cyan-400/30 text-cyan-300",
      targetTab: "auth",
    },
    {
      label: "本地文献库",
      value: String(snapshot?.paper_count ?? 0),
      sub: `占用 ${snapshot?.paper_size_text ?? "0 B"} · 成功率 ${dashboard?.success_rate ?? 0}%`,
      positive: true,
      icon: FileText,
      iconCls: "bg-indigo-500/15 border-indigo-400/30 text-indigo-300",
      targetTab: "papers",
    },
  ];

  return (
    <div className="min-h-screen text-gray-100 flex">
      {/* Sidebar */}
      <aside
        className={`fixed top-0 left-0 h-full bg-gray-950/85 backdrop-blur-xl border-r border-white/[0.06] z-40 flex flex-col transition-all duration-200 ${
          sidebarOpen ? "w-60" : "w-0 overflow-hidden"
        }`}
      >
        <div className="flex items-center gap-3 px-5 py-5 border-b border-white/[0.06] shrink-0">
          <div className="w-9 h-9 rounded-xl bg-gradient-to-br from-emerald-500 via-teal-600 to-cyan-700 shadow-lg shadow-emerald-600/25 flex items-center justify-center shrink-0">
            <svg viewBox="0 0 32 32" className="w-5 h-5" fill="none" aria-hidden="true">
              <path d="M5.5 10L10.5 22.5L16 12.5L21.5 22.5L26.5 10" stroke="white" strokeWidth="2.9" strokeLinecap="round" strokeLinejoin="round" />
              <circle cx="16" cy="7" r="2" fill="#99F6E4" />
            </svg>
          </div>
          <div className="overflow-hidden">
            <span className="font-semibold text-gray-100 tracking-tight whitespace-nowrap block text-[15px] leading-tight">
              njfu wos
            </span>
          </div>
        </div>

        <nav className="flex-1 py-4 px-3 space-y-1 overflow-y-auto">
          {NAV_ITEMS.map((item) => {
            const isActive = activeTab === item.id;
            const showAlertDot = item.id === "auth" && needsAuthAttention;
            return (
              <button
                key={item.id}
                onClick={() => setActiveTab(item.id)}
                className={`relative w-full flex items-center gap-3 px-3.5 py-2.5 rounded-xl text-sm transition-all duration-150 group whitespace-nowrap border ${
                  isActive
                    ? "bg-gradient-to-r from-blue-600/20 to-indigo-600/10 text-blue-300 border-blue-500/25 font-medium shadow-[inset_0_1px_0_rgba(255,255,255,0.06)]"
                    : "border-transparent text-gray-400 hover:bg-white/[0.04] hover:text-gray-200"
                }`}
              >
                <span
                  className={`absolute left-0 top-1/2 -translate-y-1/2 w-[3px] h-5 rounded-r-full transition-opacity bg-gradient-to-b from-cyan-400 to-blue-500 ${
                    isActive ? "opacity-100" : "opacity-0"
                  }`}
                />
                <item.icon
                  className={`w-[17px] h-[17px] shrink-0 transition-colors ${
                    isActive ? "text-blue-400" : "text-gray-500 group-hover:text-gray-300"
                  }`}
                />
                {item.label}
                {showAlertDot && (
                  <span className="ml-auto w-2 h-2 rounded-full bg-amber-400 animate-pulse" />
                )}
                {isActive && !showAlertDot && (
                  <ChevronRight className="w-3.5 h-3.5 ml-auto text-blue-400/80" />
                )}
              </button>
            );
          })}
        </nav>

        <div className="p-3.5 border-t border-white/[0.06] shrink-0">
          <button
            onClick={() => setActiveTab("auth")}
            className="w-full flex items-center gap-3 text-left p-2.5 rounded-xl bg-white/[0.025] hover:bg-white/[0.05] border border-white/[0.05] transition-all"
          >
            <div className="w-8 h-8 rounded-full bg-gradient-to-br from-blue-500 to-indigo-600 flex items-center justify-center text-xs font-semibold text-white shrink-0 shadow-md shadow-blue-600/20">
              {auth?.username ? auth.username.slice(0, 1).toUpperCase() : "N"}
            </div>
            <div className="overflow-hidden min-w-0 flex-1">
              <p className="text-xs font-medium text-gray-200 truncate">
                {auth?.username || "未配置学号"}
              </p>
              <div className="flex items-center gap-1.5 mt-0.5">
                <span
                  className={`w-1.5 h-1.5 rounded-full shrink-0 ${
                    needsAuthAttention
                      ? "bg-amber-400 animate-pulse"
                      : auth?.wos.logged_in && auth?.cnki.logged_in
                      ? "bg-emerald-400"
                      : "bg-gray-500"
                  }`}
                />
                <p className="text-[10px] text-gray-400 truncate">
                  {needsAuthAttention
                    ? "等待人工验证"
                    : auth?.wos.logged_in && auth?.cnki.logged_in
                    ? "WoS · CNKI 已连接"
                    : "点击完成统一认证"}
                </p>
              </div>
            </div>
          </button>
        </div>
      </aside>

      {/* Main area */}
      <div
        className={`flex-1 flex flex-col min-h-screen transition-all duration-200 ${
          sidebarOpen ? "ml-60" : "ml-0"
        }`}
      >
        {/* Sticky Header */}
        <header className="sticky top-0 z-30 bg-gray-950/75 backdrop-blur-xl border-b border-white/[0.06]">
          <div className="flex items-center justify-between px-6 py-3.5 gap-4">
            <div className="flex items-center gap-3.5 min-w-0">
              <button
                onClick={() => setSidebarOpen((v) => !v)}
                className="p-2 hover:bg-white/[0.06] rounded-xl text-gray-400 hover:text-gray-200 transition-colors"
                aria-label="切换侧边栏"
              >
                {sidebarOpen ? <X className="w-[18px] h-[18px]" /> : <Menu className="w-[18px] h-[18px]" />}
              </button>
              <div className="min-w-0">
                <h1 className="text-[15px] font-semibold text-gray-100 tracking-tight truncate">
                  {currentNav.label}
                </h1>
                <p className="text-[11px] text-gray-400 hidden sm:block truncate">{currentNav.subtitle}</p>
              </div>
            </div>

            <div className="flex items-center gap-2.5 shrink-0">
              <div className="relative hidden md:block">
                <Search className="absolute left-3 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-gray-500" />
                <input
                  type="text"
                  value={globalSearch}
                  onChange={(e) => setGlobalSearch(e.target.value)}
                  placeholder="筛选记录 / 文献 / 日志..."
                  className="w-52 pl-9 pr-3.5 py-1.5 bg-gray-900/80 border border-white/[0.08] rounded-xl text-xs text-gray-200 placeholder-gray-500 focus:outline-none focus:border-blue-500/70 focus:ring-2 focus:ring-blue-500/15 transition-all"
                />
              </div>

              {/* Compact live status pill + toggle */}
              <button
                onClick={handleToggleSSE}
                className={`inline-flex items-center gap-2 px-3 py-1.5 rounded-xl text-xs font-medium border transition-all ${
                  snapshot?.sse_running
                    ? "bg-emerald-500/15 text-emerald-300 border-emerald-400/30 hover:bg-emerald-500/25"
                    : snapshot?.sse_port_in_use
                    ? "bg-rose-500/15 text-rose-300 border-rose-400/30 hover:bg-rose-500/25"
                    : "bg-white/[0.05] text-gray-300 border-white/[0.1] hover:bg-white/[0.08]"
                }`}
                title={snapshot?.sse_error || "启动或停止本地多协议服务"}
              >
                <span
                  className={`w-1.5 h-1.5 rounded-full ${
                    snapshot?.sse_running
                      ? "bg-emerald-400 animate-pulse"
                      : snapshot?.sse_port_in_use
                      ? "bg-rose-400"
                      : "bg-gray-500"
                  }`}
                />
                {snapshot?.sse_running ? (
                  <>
                    服务 :{portLabel}
                    <Square className="w-2.5 h-2.5 fill-current opacity-80" />
                  </>
                ) : (
                  <>
                    {snapshot?.sse_port_in_use ? `端口 :${portLabel} 冲突` : "启动服务"}
                    <Play className="w-2.5 h-2.5 fill-current opacity-80" />
                  </>
                )}
              </button>

              <button
                onClick={() => {
                  if (needsAuthAttention) {
                    setShowChallengeModal(true);
                  } else {
                    refreshCore();
                    showToast("已刷新本地状态", true);
                  }
                }}
                className="relative p-2 hover:bg-white/[0.06] rounded-xl text-gray-400 hover:text-gray-200 transition-colors"
                title={needsAuthAttention ? "打开待处理的统一认证验证" : "刷新状态"}
              >
                <Bell className="w-[18px] h-[18px]" />
                <span
                  className={`absolute top-1.5 right-1.5 w-1.5 h-1.5 rounded-full ${
                    needsAuthAttention ? "bg-amber-400 animate-ping" : "bg-blue-500"
                  }`}
                />
              </button>
            </div>
          </div>
        </header>

        {/* Compact, friendly SSE port conflict banner */}
        {snapshot?.sse_error && (
          <div className="mx-6 mt-5 px-4 py-3 rounded-2xl bg-gradient-to-r from-rose-950/60 to-gray-900/80 border border-rose-500/30 flex items-center justify-between gap-4 flex-wrap shadow-lg shadow-rose-950/20">
            <div className="flex items-center gap-3 min-w-0">
              <div className="w-8 h-8 rounded-xl bg-rose-500/15 border border-rose-400/30 flex items-center justify-center shrink-0">
                <AlertTriangle className="w-4 h-4 text-rose-400" />
              </div>
              <div className="min-w-0">
                <p className="text-xs font-semibold text-rose-200">
                  {snapshot.sse_port_in_use
                    ? `端口 ${portLabel} 已被旧后台进程或其他程序占用`
                    : "本地多协议服务未能启动"}
                </p>
                <p className="text-[11px] text-rose-200/70 truncate max-w-[600px]" title={snapshot.sse_error}>
                  {snapshot.sse_port_in_use
                    ? "可一键切换到空闲端口启动，或在任务管理器结束占用端口的旧进程后重试"
                    : snapshot.sse_error}
                </p>
              </div>
            </div>
            <div className="flex items-center gap-2 shrink-0">
              {snapshot.sse_port_in_use && (
                <button
                  onClick={handleAutoSwitchPort}
                  disabled={portBusy}
                  className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 text-white font-medium text-xs shadow-md shadow-blue-600/25 disabled:opacity-50 transition-all"
                >
                  {portBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                  自动切换空闲端口
                </button>
              )}
              <button
                onClick={() => setActiveTab("settings")}
                className="px-3 py-1.5 rounded-xl bg-white/[0.06] hover:bg-white/[0.1] border border-white/[0.08] text-gray-200 text-xs transition-colors"
              >
                手动设置
              </button>
            </div>
          </div>
        )}

        {/* Auth Challenge Banner */}
        {needsAuthAttention && (
          <div className="mx-6 mt-4 px-4 py-3 rounded-2xl bg-gradient-to-r from-amber-950/60 to-gray-900/80 border border-amber-500/35 flex items-center justify-between gap-4 shadow-lg shadow-amber-950/20">
            <div className="flex items-center gap-3 text-xs text-amber-100">
              <div className="w-8 h-8 rounded-xl bg-amber-500/15 border border-amber-400/30 flex items-center justify-center shrink-0">
                <ShieldCheck className="w-4 h-4 text-amber-300" />
              </div>
              <div>
                <p className="font-semibold">
                  统一认证等待您完成：
                  {challenge?.kind === "device_trust"
                    ? "新设备信任确认"
                    : challenge?.kind === "dynamic_code"
                    ? "动态码二次验证"
                    : "图形验证码"}
                </p>
                <p className="text-[11px] text-amber-200/75 mt-0.5">{challenge?.message}</p>
              </div>
            </div>
            <button
              onClick={() => setShowChallengeModal(true)}
              className="px-4 py-1.5 rounded-xl bg-amber-400 hover:bg-amber-300 text-gray-950 font-semibold text-xs shrink-0 transition-colors shadow-md shadow-amber-500/20"
            >
              立即处理
            </button>
          </div>
        )}

        {/* Main Content */}
        <main className="flex-1 p-6 space-y-6">
          {!hasNativeBridge() && (
            <div className="px-4 py-3 rounded-xl bg-rose-900/30 border border-rose-800 text-xs text-rose-300">
              当前处于非 Wails 原生宿主环境中。请直接运行编译生成的原生客户端 EXE 打开。
            </div>
          )}

          {/* ================= TAB 1: DASHBOARD ================= */}
          {activeTab === "dashboard" && (
            <>
              <div className="flex items-center justify-between flex-wrap gap-3">
                <div className="flex items-center gap-3">
                  <div className="relative">
                    <button
                      onClick={() => setDateDropdownOpen((v) => !v)}
                      className="flex items-center gap-2 px-4 py-2 text-xs font-medium bg-gray-900/80 border border-white/[0.08] rounded-xl text-gray-200 hover:border-white/[0.16] transition-colors"
                    >
                      <Calendar className="w-3.5 h-3.5 text-blue-400" />
                      {DATE_RANGE_LABELS[dateRange]}
                    </button>
                    {dateDropdownOpen && (
                      <div className="absolute top-full mt-1.5 left-0 bg-gray-900/95 backdrop-blur-xl border border-white/[0.1] rounded-xl overflow-hidden shadow-2xl z-20 min-w-[145px]">
                        {(["7d", "30d", "90d", "1y"] as DateRange[]).map((r) => (
                          <button
                            key={r}
                            onClick={() => {
                              setDateRange(r);
                              setDateDropdownOpen(false);
                            }}
                            className={`w-full text-left px-4 py-2 text-xs transition-colors ${
                              dateRange === r
                                ? "bg-blue-600/20 text-blue-300 font-medium"
                                : "text-gray-300 hover:bg-white/[0.05]"
                            }`}
                          >
                            {DATE_RANGE_LABELS[r]}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                  <div className="flex gap-1 bg-gray-900/80 border border-white/[0.08] rounded-xl p-1">
                    {(["7d", "30d", "90d", "1y"] as DateRange[]).map((r) => (
                      <button
                        key={r}
                        onClick={() => setDateRange(r)}
                        className={`px-3 py-1 rounded-lg text-xs font-medium transition-all ${
                          dateRange === r
                            ? "bg-gradient-to-r from-blue-600 to-indigo-600 text-white shadow-sm"
                            : "text-gray-400 hover:text-gray-200"
                        }`}
                      >
                        {r}
                      </button>
                    ))}
                  </div>
                </div>
                <button
                  onClick={refreshCore}
                  className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs bg-gray-900/80 border border-white/[0.08] rounded-xl text-gray-300 hover:border-white/[0.16] hover:text-white transition-colors"
                >
                  <RefreshCw className="w-3.5 h-3.5" />
                  刷新统计
                </button>
              </div>

              {/* 4 KPI cards */}
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
                {kpiCards.map((stat) => (
                  <button
                    key={stat.label}
                    onClick={() => setActiveTab(stat.targetTab)}
                    className="text-left glass-card glass-card-hover rounded-2xl p-5 flex flex-col justify-between group"
                  >
                    <div className="flex items-center justify-between w-full mb-4">
                      <span className="text-[11px] font-medium text-gray-400 tracking-wide">
                        {stat.label}
                      </span>
                      <div className={`w-9 h-9 rounded-xl border flex items-center justify-center transition-transform group-hover:scale-105 ${stat.iconCls}`}>
                        <stat.icon className="w-4 h-4" />
                      </div>
                    </div>
                    <div className="text-2xl font-bold text-gray-50 tracking-tight tabular-nums mb-1.5">
                      {stat.value}
                    </div>
                    <div
                      className={`flex items-center gap-1.5 text-[11px] font-medium ${
                        stat.positive ? "text-emerald-300/90" : "text-amber-300/90"
                      }`}
                    >
                      <span className={`w-1.5 h-1.5 rounded-full shrink-0 ${stat.positive ? "bg-emerald-400" : "bg-amber-400"}`} />
                      <span className="truncate">{stat.sub}</span>
                    </div>
                  </button>
                ))}
              </div>

              {/* Charts row */}
              <div className="grid lg:grid-cols-5 gap-6">
                <div className="lg:col-span-3 glass-card rounded-2xl p-6">
                  <div className="flex items-center justify-between mb-6">
                    <div>
                      <h2 className="text-sm font-semibold text-gray-100">请求与任务分布</h2>
                      <p className="text-xs text-gray-400 mt-0.5 tabular-nums">
                        {DATE_RANGE_LABELS[dateRange]} · 共 {dashboard?.total_requests ?? 0} 次（检索 {dashboard?.total_searches ?? 0} · 下载 {dashboard?.total_downloads ?? 0}）
                      </p>
                    </div>
                    <span className="px-2.5 py-1 text-[10px] font-medium bg-blue-500/15 text-blue-300 rounded-full border border-blue-400/25">
                      柱状分布
                    </span>
                  </div>

                  <div className="flex items-end gap-1.5 h-44 relative">
                    <div className="absolute inset-0 flex flex-col justify-between pointer-events-none pb-6">
                      {[100, 75, 50, 25, 0].map((pct) => (
                        <div key={pct} className="flex items-center gap-2.5">
                          <span className="text-[9px] text-gray-500 w-6 text-right tabular-nums">
                            {Math.round((maxBar * pct) / 100)}
                          </span>
                          <div className="flex-1 border-t border-dashed border-white/[0.06]" />
                        </div>
                      ))}
                    </div>

                    <div className={`flex-1 flex items-end pl-9 h-full pb-6 relative ${barData.length > 14 ? "gap-1" : "gap-2"}`}>
                      {barData.map((d, i) => {
                        const heightPct = d.value > 0 ? Math.max((d.value / maxBar) * 100, 6) : 0;
                        const isHovered = hoveredBar === i;
                        const isDense = barData.length > 14;
                        const showTick =
                          !isDense || i === 0 || i === barData.length - 1 || (barData.length - 1 - i) % 5 === 0;
                        return (
                          <div
                            key={i}
                            className="flex-1 min-w-0 flex flex-col items-center gap-1.5 h-full justify-end"
                            onMouseEnter={() => d.value > 0 && setHoveredBar(i)}
                            onMouseLeave={() => setHoveredBar(null)}
                          >
                            {isHovered && d.value > 0 && (
                              <div className="absolute -top-7 bg-gray-800/95 border border-white/10 text-gray-100 text-[10px] font-medium px-2.5 py-1 rounded-lg whitespace-nowrap shadow-xl z-10 pointer-events-none tabular-nums">
                                {d.range || d.label}：{d.value} 次
                              </div>
                            )}
                            <div className={`w-full relative ${isDense ? "max-w-[16px]" : "max-w-[34px]"}`} style={{ height: `${heightPct}%` }}>
                              <div
                                className={`absolute inset-0 transition-all duration-150 ${isDense ? "rounded-t-sm" : "rounded-t-lg"} ${
                                  d.value === 0
                                    ? "bg-transparent"
                                    : isHovered
                                    ? "bg-gradient-to-t from-blue-500 via-sky-400 to-cyan-300 shadow-[0_0_16px_rgba(56,189,248,0.45)]"
                                    : "bg-gradient-to-t from-blue-700/90 via-blue-500/90 to-cyan-400/90"
                                }`}
                              />
                            </div>
                            <span className="h-3 text-[9px] text-gray-500 tabular-nums leading-none whitespace-nowrap">
                              {showTick ? d.label : ""}
                            </span>
                          </div>
                        );
                      })}
                      {(dashboard?.total_requests ?? 0) === 0 && (
                        <div className="absolute inset-0 bottom-6 flex items-center justify-center pointer-events-none">
                          <span className="px-3 py-1 rounded-full bg-gray-900/90 border border-white/[0.06] text-[11px] text-gray-500">
                            暂无操作记录，登录后即可自动统计
                          </span>
                        </div>
                      )}
                    </div>
                  </div>
                </div>

                <div className="lg:col-span-2 glass-card rounded-2xl p-6 flex flex-col justify-between">
                  <div className="flex items-center justify-between mb-4">
                    <div>
                      <h2 className="text-sm font-semibold text-gray-100">请求成功率趋势</h2>
                      <p className="text-xs text-gray-400 mt-0.5">{DATE_RANGE_LABELS[dateRange]}</p>
                    </div>
                    <span className="px-2.5 py-1 text-[10px] font-medium bg-cyan-500/15 text-cyan-300 rounded-full border border-cyan-400/25">
                      趋势曲线
                    </span>
                  </div>

                  <AreaChart data={lineData} />

                  <div className="mt-4 grid grid-cols-3 gap-2 text-xs border-t border-white/[0.06] pt-4">
                    <div className="rounded-xl bg-white/[0.025] px-3 py-2">
                      <p className="text-[10px] text-gray-500">峰值</p>
                      <p className="font-semibold text-emerald-300 mt-0.5 tabular-nums">{dashboard?.peak ?? 0}%</p>
                    </div>
                    <div className="rounded-xl bg-white/[0.025] px-3 py-2">
                      <p className="text-[10px] text-gray-500">平均</p>
                      <p className="font-semibold text-blue-300 mt-0.5 tabular-nums">{dashboard?.average ?? 0}%</p>
                    </div>
                    <div className="rounded-xl bg-white/[0.025] px-3 py-2">
                      <p className="text-[10px] text-gray-500">最低</p>
                      <p className="font-semibold text-gray-200 mt-0.5 tabular-nums">{dashboard?.low ?? 0}%</p>
                    </div>
                  </div>
                </div>
              </div>

              {/* Sortable activity table */}
              <div className="glass-card rounded-2xl overflow-hidden">
                <div className="px-6 py-4 border-b border-white/[0.06] flex items-center justify-between">
                  <div>
                    <h2 className="text-sm font-semibold text-gray-100">近期活动记录</h2>
                    <p className="text-xs text-gray-400 mt-0.5">点击列标题排序 · 100% 来自本地真实调用</p>
                  </div>
                  <span className="px-2.5 py-1 rounded-full bg-white/[0.04] border border-white/[0.06] text-[11px] text-gray-400 tabular-nums">
                    {sortedEntries.length} 条记录
                  </span>
                </div>
                <div className="overflow-x-auto">
                  <table className="w-full text-sm">
                    <thead>
                      <tr className="border-b border-white/[0.06] bg-white/[0.02]">
                        {(
                          [
                            { key: "timestamp", label: "时间" },
                            { key: "service", label: "服务" },
                            { key: "type", label: "类型" },
                            { key: "title", label: "内容" },
                            { key: "duration_ms", label: "耗时" },
                            { key: "status", label: "状态" },
                          ] as { key: keyof ActivityEntry; label: string }[]
                        ).map((col) => (
                          <th
                            key={col.key}
                            onClick={() => handleSort(col.key)}
                            className="text-left py-3 px-4 text-[11px] font-medium text-gray-400 uppercase tracking-wider cursor-pointer hover:text-gray-200 select-none transition-colors"
                          >
                            {col.label}
                            <SortIcon field={col.key} />
                          </th>
                        ))}
                      </tr>
                    </thead>
                    <tbody>
                      {sortedEntries.length === 0 ? (
                        <tr>
                          <td colSpan={6} className="py-12 text-center text-xs text-gray-500">
                            暂无活动记录。完成统一认证或进行一次检索/下载后将自动在此展示。
                          </td>
                        </tr>
                      ) : (
                        sortedEntries.map((row, i) => {
                          const badge = statusBadge(row.status);
                          return (
                            <tr
                              key={row.id + "-" + i}
                              className={`border-b border-white/[0.04] hover:bg-white/[0.03] transition-colors ${
                                i === sortedEntries.length - 1 ? "border-b-0" : ""
                              }`}
                            >
                              <td className="py-3 px-4 text-xs font-mono text-gray-500 tabular-nums whitespace-nowrap">
                                {row.timestamp}
                              </td>
                              <td className="py-3 px-4">
                                <span className="px-2 py-0.5 rounded-md bg-blue-500/10 border border-blue-400/20 text-[10px] uppercase font-medium text-blue-300">
                                  {row.service}
                                </span>
                              </td>
                              <td className="py-3 px-4 text-xs text-gray-400">{row.type}</td>
                              <td className="py-3 px-4">
                                <p className="text-gray-200 font-medium text-xs truncate max-w-[340px]">
                                  {row.title}
                                </p>
                                {row.detail && (
                                  <p className="text-[11px] text-gray-500 truncate max-w-[340px]">
                                    {row.detail}
                                  </p>
                                )}
                              </td>
                              <td className="py-3 px-4 text-xs font-mono text-gray-400 tabular-nums whitespace-nowrap">
                                {row.duration_ms > 0 ? `${row.duration_ms} ms` : "-"}
                              </td>
                              <td className="py-3 px-4">
                                <span className={`inline-flex items-center px-2.5 py-0.5 rounded-full text-[11px] font-medium ${badge.cls}`}>
                                  {badge.label}
                                </span>
                              </td>
                            </tr>
                          );
                        })
                      )}
                    </tbody>
                  </table>
                </div>
              </div>
            </>
          )}

          {/* ================= TAB 2: UNIFIED AUTH ================= */}
          {activeTab === "auth" && (
            <div className="space-y-6">
              <div className="grid md:grid-cols-2 gap-4">
                {[
                  { svc: auth?.wos, key: "wos" as const, desc: "通过 NJFU Shibboleth IdP 获取 Clarivate SID 与全域 Cookie" },
                  { svc: auth?.cnki, key: "cnki" as const, desc: "通过 CARSI / Shibboleth 获取 LID 与 SID_kns_new 凭证" },
                ].map(({ svc, key, desc }) => (
                  <div
                    key={key}
                    className="glass-card rounded-2xl p-5 flex flex-col justify-between gap-4"
                  >
                    <div className="flex items-start justify-between gap-3">
                      <div>
                        <h3 className="text-sm font-semibold text-gray-100">{svc?.name || key}</h3>
                        <p className="text-xs text-gray-400 mt-1">{desc}</p>
                      </div>
                      <span
                        className={`inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[11px] font-medium border shrink-0 ${
                          svc?.logged_in && svc?.valid
                            ? "bg-emerald-500/15 text-emerald-300 border-emerald-400/30"
                            : "bg-amber-500/15 text-amber-300 border-amber-400/30"
                        }`}
                      >
                        <span className={`w-1.5 h-1.5 rounded-full ${svc?.logged_in && svc?.valid ? "bg-emerald-400" : "bg-amber-400"}`} />
                        {svc?.logged_in && svc?.valid ? "已连接" : "需登录"}
                      </span>
                    </div>
                    <div className="grid grid-cols-3 gap-3 text-xs border-t border-white/[0.06] pt-3.5">
                      <div>
                        <p className="text-[10px] text-gray-500">凭证</p>
                        <p className="font-mono text-gray-200 mt-0.5 truncate">{svc?.token_hint || "-"}</p>
                      </div>
                      <div>
                        <p className="text-[10px] text-gray-500">Cookie 数</p>
                        <p className="text-gray-200 mt-0.5 tabular-nums">{svc?.cookie_count ?? 0}</p>
                      </div>
                      <div>
                        <p className="text-[10px] text-gray-500">最近认证</p>
                        <p className="text-gray-200 mt-0.5 truncate tabular-nums">{svc?.last_auth || "-"}</p>
                      </div>
                    </div>
                  </div>
                ))}
              </div>

              <div className="glass-card rounded-2xl p-6 space-y-5">
                <div className="flex items-center justify-between flex-wrap gap-3">
                  <div>
                    <h2 className="text-sm font-semibold text-gray-100">NJFU 统一身份认证登录</h2>
                    <p className="text-xs text-gray-400 mt-1">
                      支持新版 CAS RSA 加密、AES 回退、新设备信任选择（trustDevice）、图形验证码与动态码二次验证。
                      已禁止无意义的表单死循环提交。
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    <button
                      onClick={handleCheckSessionsLive}
                      disabled={authBusy !== null}
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-xs bg-white/[0.05] border border-white/[0.08] text-gray-200 hover:bg-white/[0.09] disabled:opacity-50 transition-colors"
                    >
                      {authBusy === "check" ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Activity className="w-3.5 h-3.5" />}
                      在线检测会话
                    </button>
                    <button
                      onClick={handleLogoutAll}
                      disabled={authBusy !== null}
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-xs bg-rose-500/10 border border-rose-500/30 text-rose-300 hover:bg-rose-500/20 disabled:opacity-50 transition-colors"
                    >
                      <LogOut className="w-3.5 h-3.5" />
                      清除 Cookie
                    </button>
                  </div>
                </div>

                {auth?.paused_reason && (
                  <div className="px-4 py-3 rounded-xl bg-gray-950/70 border border-amber-500/25 text-xs text-amber-200/90 flex items-start gap-2.5">
                    <AlertTriangle className="w-4 h-4 text-amber-400 shrink-0 mt-0.5" />
                    <span className="leading-relaxed break-all">后台自动保活已暂停：{auth.paused_reason}</span>
                  </div>
                )}

                <div className="grid md:grid-cols-2 gap-4">
                  <div>
                    <label className="block text-xs font-medium text-gray-400 mb-1.5">学号 / 工号</label>
                    <input
                      type="text"
                      value={authUsername}
                      onChange={(e) => setAuthUsername(e.target.value)}
                      placeholder="例如：2023xxxxxx"
                      className="w-full px-4 py-2.5 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 transition-all"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-gray-400 mb-1.5">
                      统一认证密码{" "}
                      {settings?.has_password && <span className="text-emerald-400 font-normal">（已保存，留空沿用）</span>}
                    </label>
                    <div className="relative">
                      <input
                        type={showPwd ? "text" : "password"}
                        value={authPassword}
                        onChange={(e) => setAuthPassword(e.target.value)}
                        placeholder={settings?.has_password ? "••••••••（留空保持不变）" : "请输入统一认证密码"}
                        className="w-full px-4 py-2.5 pr-10 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 transition-all"
                      />
                      <button
                        type="button"
                        onClick={() => setShowPwd((v) => !v)}
                        className="absolute right-3 top-1/2 -translate-y-1/2 text-gray-500 hover:text-gray-300"
                      >
                        {showPwd ? <EyeOff className="w-4 h-4" /> : <Eye className="w-4 h-4" />}
                      </button>
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-center gap-3 pt-1">
                  <button
                    onClick={() => handleSaveCredentialsAndLogin("all")}
                    disabled={authBusy !== null}
                    className="inline-flex items-center gap-2 px-5 py-2.5 rounded-xl text-sm font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 disabled:opacity-50 text-white shadow-lg shadow-blue-600/25 transition-all"
                  >
                    {authBusy === "all" ? <Loader2 className="w-4 h-4 animate-spin" /> : <ShieldCheck className="w-4 h-4" />}
                    一键登录 WoS + CNKI
                  </button>
                  <button
                    onClick={() => handleSaveCredentialsAndLogin("wos")}
                    disabled={authBusy !== null}
                    className="inline-flex items-center gap-2 px-4 py-2.5 rounded-xl text-xs font-medium bg-white/[0.05] hover:bg-white/[0.09] border border-white/[0.08] text-gray-200 disabled:opacity-50 transition-colors"
                  >
                    {authBusy === "wos" && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                    仅登录 WoS
                  </button>
                  <button
                    onClick={() => handleSaveCredentialsAndLogin("cnki")}
                    disabled={authBusy !== null}
                    className="inline-flex items-center gap-2 px-4 py-2.5 rounded-xl text-xs font-medium bg-white/[0.05] hover:bg-white/[0.09] border border-white/[0.08] text-gray-200 disabled:opacity-50 transition-colors"
                  >
                    {authBusy === "cnki" && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                    仅登录 CNKI
                  </button>
                  {needsAuthAttention && (
                    <button
                      onClick={() => setShowChallengeModal(true)}
                      className="inline-flex items-center gap-2 px-4 py-2.5 rounded-xl text-xs font-semibold bg-amber-400 hover:bg-amber-300 text-gray-950 transition-colors"
                    >
                      继续完成当前验证
                    </button>
                  )}
                </div>
              </div>
            </div>
          )}

          {/* ================= TAB 3: PAPERS LIBRARY ================= */}
          {activeTab === "papers" && (
            <div className="space-y-6">
              <div className="flex items-center justify-between flex-wrap gap-3">
                <p className="text-xs text-gray-400">
                  沙盒目录：<code className="text-gray-200">{settings?.download_abs_dir || "download"}</code> · 共 {filteredPapers.length} 个文件
                </p>
                <div className="flex items-center gap-2">
                  <button
                    onClick={async () => {
                      const res = await getApp().OpenDownloadFolder();
                      if (!res.ok) showToast(res.message, false);
                    }}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs bg-white/[0.05] border border-white/[0.08] rounded-xl text-gray-200 hover:bg-white/[0.09] transition-colors"
                  >
                    <FolderOpen className="w-3.5 h-3.5" />
                    打开下载目录
                  </button>
                  <button
                    onClick={loadPapers}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs bg-white/[0.05] border border-white/[0.08] rounded-xl text-gray-300 hover:bg-white/[0.09] transition-colors"
                  >
                    <RefreshCw className="w-3.5 h-3.5" />
                    刷新列表
                  </button>
                </div>
              </div>

              <div className="grid lg:grid-cols-5 gap-6">
                <div className="lg:col-span-3 glass-card rounded-2xl overflow-hidden">
                  <div className="overflow-x-auto">
                    <table className="w-full text-sm">
                      <thead>
                        <tr className="border-b border-white/[0.06] bg-white/[0.02]">
                          <th className="text-left py-3 px-4 text-[11px] font-medium text-gray-400 uppercase tracking-wider">文件名</th>
                          <th className="text-left py-3 px-4 text-[11px] font-medium text-gray-400 uppercase tracking-wider">大小</th>
                          <th className="text-right py-3 px-4 text-[11px] font-medium text-gray-400 uppercase tracking-wider">操作</th>
                        </tr>
                      </thead>
                      <tbody>
                        {filteredPapers.length === 0 ? (
                          <tr>
                            <td colSpan={3} className="py-14 text-center text-xs text-gray-500">
                              下载目录暂无文献文件
                            </td>
                          </tr>
                        ) : (
                          filteredPapers.map((f) => (
                            <tr
                              key={f.relative_path}
                              className={`border-b border-white/[0.04] hover:bg-white/[0.03] transition-colors ${
                                previewPath === f.relative_path ? "bg-blue-600/10" : ""
                              }`}
                            >
                              <td className="py-3 px-4">
                                <p className="text-xs font-medium text-gray-200 truncate max-w-[300px]" title={f.relative_path}>
                                  {f.name}
                                </p>
                                <p className="text-[10px] font-mono text-gray-500 truncate max-w-[300px]">
                                  {f.relative_path}
                                </p>
                              </td>
                              <td className="py-3 px-4 text-xs text-gray-400 tabular-nums whitespace-nowrap">
                                {f.size_human}
                              </td>
                              <td className="py-3 px-4 text-right whitespace-nowrap space-x-1.5">
                                <button
                                  onClick={() => handlePreviewPaper(f.relative_path, 1)}
                                  className="px-2.5 py-1 rounded-lg text-[11px] bg-blue-500/15 text-blue-300 border border-blue-400/30 hover:bg-blue-500/25 transition-colors"
                                >
                                  预览文本
                                </button>
                                <button
                                  onClick={async () => {
                                    const res = await getApp().OpenPaperFile(f.relative_path);
                                    if (!res.ok) showToast(res.message, false);
                                  }}
                                  className="px-2.5 py-1 rounded-lg text-[11px] bg-white/[0.05] text-gray-300 border border-white/[0.08] hover:bg-white/[0.1] transition-colors"
                                >
                                  打开
                                </button>
                              </td>
                            </tr>
                          ))
                        )}
                      </tbody>
                    </table>
                  </div>
                </div>

                <div className="lg:col-span-2 glass-card rounded-2xl p-5 flex flex-col max-h-[560px]">
                  <div className="flex items-center justify-between mb-3 pb-3 border-b border-white/[0.06]">
                    <h3 className="text-xs font-semibold text-gray-200 truncate">
                      {previewPath ? previewPath : "PDF 文本层预览"}
                    </h3>
                    {paperPreview && typeof paperPreview.total_pages === "number" && paperPreview.total_pages > 0 && (
                      <div className="flex items-center gap-1.5 text-[11px] shrink-0">
                        <button
                          disabled={previewPage <= 1 || previewLoading}
                          onClick={() => handlePreviewPaper(previewPath, previewPage - 1)}
                          className="px-2 py-0.5 rounded-lg bg-white/[0.05] border border-white/[0.08] disabled:opacity-40"
                        >
                          上一页
                        </button>
                        <span className="text-gray-400 font-mono tabular-nums">
                          {previewPage}/{paperPreview.total_pages}
                        </span>
                        <button
                          disabled={previewPage >= paperPreview.total_pages || previewLoading}
                          onClick={() => handlePreviewPaper(previewPath, previewPage + 1)}
                          className="px-2 py-0.5 rounded-lg bg-white/[0.05] border border-white/[0.08] disabled:opacity-40"
                        >
                          下一页
                        </button>
                      </div>
                    )}
                  </div>
                  <div className="flex-1 overflow-y-auto text-xs text-gray-300 leading-relaxed whitespace-pre-wrap">
                    {previewLoading ? (
                      <div className="flex items-center justify-center h-40 text-gray-500 gap-2">
                        <Loader2 className="w-4 h-4 animate-spin" />
                        正在解析 PDF...
                      </div>
                    ) : paperPreview?.pages?.length ? (
                      paperPreview.pages.map((p) => p.text).join("\n\n")
                    ) : paperPreview?.content || paperPreview?.text ? (
                      paperPreview.content || paperPreview.text
                    ) : (
                      <div className="flex items-center justify-center h-40 text-gray-500">
                        在左侧点击“预览文本”查看纯 Go 解析结果
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </div>
          )}

          {/* ================= TAB 4: SEARCH & DOWNLOAD ================= */}
          {activeTab === "search" && (
            <div className="space-y-6">
              <div className="glass-card rounded-2xl p-5 flex flex-wrap items-center gap-3">
                <div className="flex gap-1 bg-gray-950/80 border border-white/[0.08] rounded-xl p-1">
                  {(["cnki", "wos"] as const).map((src) => (
                    <button
                      key={src}
                      onClick={() => {
                        setSearchSource(src);
                        if (src === "cnki" && searchPageSize > 50) {
                          setSearchPageSize(50);
                        }
                        setSearchPage(1);
                        setSearchTotal(0);
                        setSearchTotalPages(0);
                        setSearchHasMore(false);
                      }}
                      className={`px-3 py-1.5 rounded-lg text-xs font-medium transition-all ${
                        searchSource === src
                          ? "bg-gradient-to-r from-blue-600 to-indigo-600 text-white shadow-sm"
                          : "text-gray-400 hover:text-gray-200"
                      }`}
                    >
                      {src === "cnki" ? "CNKI 知网" : "Web of Science"}
                    </button>
                  ))}
                </div>
                {searchSource === "cnki" && (
                  <select
                    value={searchType}
                    onChange={(e) => {
                      setSearchType(e.target.value);
                      setSearchPage(1);
                      setSearchTotal(0);
                      setSearchTotalPages(0);
                      setSearchHasMore(false);
                    }}
                    className="px-3 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-xs text-gray-200 focus:outline-none focus:border-blue-500"
                  >
                    {["主题", "篇名", "关键词", "摘要", "全文", "作者", "机构"].map((t) => (
                      <option key={t} value={t}>{t}</option>
                    ))}
                  </select>
                )}
                <select
                  value={searchPageSize}
                  onChange={(e) => {
                    const nextSize = Number(e.target.value) || 20;
                    setSearchPageSize(nextSize);
                    setSearchPage(1);
                    setSearchTotal(0);
                    setSearchTotalPages(0);
                    setSearchHasMore(false);
                  }}
                  title="每页显示条数"
                  className="px-3 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-xs text-gray-200 focus:outline-none focus:border-blue-500 tabular-nums"
                >
                  {(searchSource === "wos" ? [10, 20, 50, 100] : [10, 20, 50]).map((n) => (
                    <option key={n} value={n}>每页 {n} 条</option>
                  ))}
                </select>
                <input
                  type="text"
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  onKeyDown={(e) => e.key === "Enter" && handleSearch(1)}
                  placeholder={searchSource === "cnki" ? "输入中文关键词，如：矢量偏振光束" : "Enter keywords, e.g., vector polarization beam"}
                  className="flex-1 min-w-[240px] px-4 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 transition-all"
                />
                <button
                  onClick={() => handleSearch(1)}
                  disabled={searchBusy}
                  className="inline-flex items-center gap-2 px-5 py-2 rounded-xl text-sm font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 disabled:opacity-50 text-white shadow-lg shadow-blue-600/25 transition-all"
                >
                  {searchBusy ? <Loader2 className="w-4 h-4 animate-spin" /> : <Search className="w-4 h-4" />}
                  检索
                </button>
              </div>

              <div className="glass-card rounded-2xl overflow-hidden">
                <div className="px-6 py-4 border-b border-white/[0.06] flex items-center justify-between flex-wrap gap-3">
                  <div className="flex items-center gap-3">
                    <h2 className="text-sm font-semibold text-gray-100">检索结果</h2>
                    <span className="text-xs text-gray-400 tabular-nums">
                      {searchTotal > 0
                        ? `共命中 ${searchTotal.toLocaleString()} 条 · 第 ${searchPage}${searchTotalPages > 0 ? ` / ${searchTotalPages.toLocaleString()}` : ""} 页（本页 ${searchResults.length} 条）`
                        : `本页 ${searchResults.length} 条`}
                    </span>
                  </div>
                  {(searchResults.length > 0 || searchPage > 1) && (
                    <div className="flex items-center gap-2 text-xs">
                      <button
                        disabled={searchBusy || searchPage <= 1}
                        onClick={() => handleSearch(searchPage - 1, undefined, true)}
                        className="px-3 py-1 rounded-lg bg-white/[0.05] hover:bg-white/[0.1] border border-white/[0.08] text-gray-200 disabled:opacity-40 transition-colors"
                      >
                        上一页
                      </button>
                      <span className="text-gray-400 font-mono tabular-nums px-1">
                        {searchPage}{searchTotalPages > 0 ? ` / ${searchTotalPages.toLocaleString()}` : ""}
                      </span>
                      <button
                        disabled={searchBusy || !searchHasMore}
                        onClick={() => handleSearch(searchPage + 1, undefined, true)}
                        className="px-3 py-1 rounded-lg bg-white/[0.05] hover:bg-white/[0.1] border border-white/[0.08] text-gray-200 disabled:opacity-40 transition-colors"
                      >
                        下一页
                      </button>
                    </div>
                  )}
                </div>
                <div className="divide-y divide-white/[0.04]">
                  {searchResults.length === 0 ? (
                    <div className="py-14 text-center text-xs text-gray-500">
                      输入关键词后点击“检索”，支持一键下载 PDF 到本地沙盒目录。
                    </div>
                  ) : (
                    searchResults.map((item, idx) => (
                      <div key={idx} className="p-5 hover:bg-white/[0.025] transition-colors flex items-start justify-between gap-4">
                        <div className="space-y-1 min-w-0">
                          <h3 className="text-sm font-medium text-gray-100">{item.title || "未命名文献"}</h3>
                          <p className="text-xs text-gray-400">
                            {item.authors || "未知作者"} · {item.source || "未知来源"} · {item.date || "-"}
                          </p>
                          {(item.doi || item.wos_id) && (
                            <p className="text-[11px] font-mono text-gray-500">
                              {item.doi ? `DOI: ${item.doi}` : ""} {item.wos_id ? `WoS: ${item.wos_id}` : ""}
                            </p>
                          )}
                          {item.abstract && (
                            <p className="text-xs text-gray-500 line-clamp-2 mt-1">{item.abstract}</p>
                          )}
                        </div>
                        <button
                          onClick={() => handleDownloadItem(item, idx)}
                          disabled={downloadingIdx !== null}
                          className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl text-xs font-medium bg-blue-500/15 text-blue-300 border border-blue-400/30 hover:bg-blue-500/25 disabled:opacity-50 shrink-0 transition-colors"
                        >
                          {downloadingIdx === idx ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Download className="w-3.5 h-3.5" />}
                          下载 PDF
                        </button>
                      </div>
                    ))
                  )}
                </div>
                {searchTotal > (lastSearch?.pageSize ?? searchPageSize) && (
                  <div className="px-6 py-3.5 border-t border-white/[0.06] flex items-center justify-between text-xs text-gray-400">
                    <span className="tabular-nums">
                      第 {(searchPage - 1) * (lastSearch?.pageSize ?? searchPageSize) + 1} - {(searchPage - 1) * (lastSearch?.pageSize ?? searchPageSize) + searchResults.length} 条，共 {searchTotal.toLocaleString()} 条
                    </span>
                    <div className="flex items-center gap-2">
                      <button
                        disabled={searchBusy || searchPage <= 1}
                        onClick={() => handleSearch(searchPage - 1, undefined, true)}
                        className="px-3 py-1 rounded-lg bg-white/[0.05] hover:bg-white/[0.1] border border-white/[0.08] text-gray-200 disabled:opacity-40 transition-colors"
                      >
                        上一页
                      </button>
                      <button
                        disabled={searchBusy || !searchHasMore}
                        onClick={() => handleSearch(searchPage + 1, undefined, true)}
                        className="px-3 py-1 rounded-lg bg-white/[0.05] hover:bg-white/[0.1] border border-white/[0.08] text-gray-200 disabled:opacity-40 transition-colors"
                      >
                        下一页
                      </button>
                    </div>
                  </div>
                )}
              </div>
            </div>
          )}

          {/* ================= TAB 5: LOGS ================= */}
          {activeTab === "logs" && (
            <div className="space-y-4">
              <div className="flex items-center justify-between flex-wrap gap-3">
                <div className="flex gap-1 bg-gray-900/80 border border-white/[0.08] rounded-xl p-1">
                  {(["ALL", "INFO", "WARN", "ERROR"] as const).map((lvl) => (
                    <button
                      key={lvl}
                      onClick={() => setLogLevelFilter(lvl)}
                      className={`px-3 py-1 rounded-lg text-xs font-medium transition-all ${
                        logLevelFilter === lvl
                          ? "bg-gradient-to-r from-blue-600 to-indigo-600 text-white"
                          : "text-gray-400 hover:text-gray-200"
                      }`}
                    >
                      {lvl}
                    </button>
                  ))}
                </div>
                <div className="flex items-center gap-2">
                  <button
                    onClick={async () => {
                      const res = await getApp().OpenLogFile();
                      if (!res.ok) showToast(res.message, false);
                    }}
                    className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl text-xs bg-white/[0.05] border border-white/[0.08] text-gray-200 hover:bg-white/[0.09]"
                  >
                    <FileText className="w-3.5 h-3.5" />
                    打开 debug.log
                  </button>
                  <button
                    onClick={async () => {
                      await getApp().ClearLogs();
                      setLogs([]);
                    }}
                    className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl text-xs bg-white/[0.05] border border-white/[0.08] text-gray-300 hover:bg-white/[0.09]"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                    清空
                  </button>
                </div>
              </div>

              <div className="glass-card rounded-2xl p-4 font-mono text-[11px] h-[540px] overflow-y-auto space-y-1">
                {filteredLogs.length === 0 ? (
                  <p className="text-gray-500 text-center py-10">暂无日志输出</p>
                ) : (
                  filteredLogs.map((l) => (
                    <div key={l.id} className="flex gap-3 leading-relaxed hover:bg-white/[0.02] px-2 py-0.5 rounded">
                      <span className="text-gray-600 shrink-0 tabular-nums">{l.timestamp}</span>
                      <span
                        className={`shrink-0 w-12 font-semibold ${
                          l.level === "ERROR"
                            ? "text-rose-400"
                            : l.level === "WARN"
                            ? "text-amber-400"
                            : "text-cyan-400"
                        }`}
                      >
                        [{l.level}]
                      </span>
                      <span className="text-gray-300 break-all">{l.message}</span>
                    </div>
                  ))
                )}
                <div ref={logEndRef} />
              </div>
            </div>
          )}

          {/* ================= TAB 6: API DOCS ================= */}
          {activeTab === "docs" && (
            <ApiDocsPanel docs={apiDocs} onCopy={copyText} onRefresh={refreshCore} />
          )}

          {/* ================= TAB 7: SETTINGS ================= */}
          {activeTab === "settings" && settings && (
            <div className="grid lg:grid-cols-5 gap-6">
              <form
                onSubmit={handleSaveSettings}
                className="lg:col-span-3 glass-card rounded-2xl p-6 space-y-4"
              >
                <div className="flex items-center justify-between">
                  <h2 className="text-sm font-semibold text-gray-100">服务与路径设置</h2>
                  <button
                    type="button"
                    onClick={handleAutoSwitchPort}
                    disabled={portBusy}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-[11px] font-medium bg-blue-500/15 border border-blue-400/30 text-blue-300 hover:bg-blue-500/25 disabled:opacity-50"
                  >
                    <Zap className="w-3 h-3" />
                    自动选空闲端口并重启服务
                  </button>
                </div>

                <div className="grid sm:grid-cols-2 gap-4">
                  <div>
                    <label className="block text-xs text-gray-400 mb-1.5">服务监听端口</label>
                    <input
                      type="number"
                      min={1}
                      max={65535}
                      value={portInput}
                      onChange={(e) => setPortInput(e.target.value)}
                      className="w-full px-3.5 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 tabular-nums focus:outline-none focus:border-blue-500"
                    />
                  </div>
                  <div className="flex items-end pb-2">
                    <label className="flex items-center gap-2.5 text-xs text-gray-300 cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={settings.listen_public}
                        onChange={(e) => setSettings({ ...settings, listen_public: e.target.checked })}
                        className="w-4 h-4 accent-blue-600 rounded"
                      />
                      监听 0.0.0.0（允许局域网访问）
                    </label>
                  </div>
                </div>

                <div>
                  <label className="block text-xs text-gray-400 mb-1.5">下载沙盒目录 (download_path)</label>
                  <input
                    type="text"
                    value={settings.download_path}
                    onChange={(e) => setSettings({ ...settings, download_path: e.target.value })}
                    className="w-full px-3.5 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 focus:outline-none focus:border-blue-500"
                  />
                </div>

                <div>
                  <label className="block text-xs text-gray-400 mb-1.5">
                    Unpaywall 联系邮箱（仅 DOI / WoS 开放获取 PDF 下载需要）
                  </label>
                  <input
                    type="email"
                    value={settings.unpaywall_email}
                    onChange={(e) => setSettings({ ...settings, unpaywall_email: e.target.value })}
                    placeholder="you@example.com"
                    className="w-full px-3.5 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-sm text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500"
                  />
                </div>

                <div>
                  <label className="block text-xs text-gray-400 mb-1.5">
                    HTTP 接口访问令牌 (api_token，可选){" "}
                    {settings.has_api_token && (
                      <span className="text-emerald-400 font-normal">（已启用，留空保持不变）</span>
                    )}
                  </label>
                  <div className="flex gap-2">
                    <input
                      type="password"
                      value={settings.api_token || ""}
                      onChange={(e) =>
                        setSettings({ ...settings, api_token: e.target.value, clear_api_token: false })
                      }
                      placeholder={
                        settings.has_api_token
                          ? "••••••••（输入新令牌覆盖）"
                          : "开启 0.0.0.0 局域网监听时强烈建议设置"
                      }
                      className="flex-1 px-3.5 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-xs font-mono text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500"
                    />
                    {settings.has_api_token && (
                      <button
                        type="button"
                        onClick={() =>
                          setSettings({
                            ...settings,
                            api_token: "",
                            has_api_token: false,
                            clear_api_token: true,
                          })
                        }
                        className="px-3 py-2 rounded-xl text-xs bg-rose-500/15 border border-rose-500/30 text-rose-300 hover:bg-rose-500/25 shrink-0"
                      >
                        清除令牌
                      </button>
                    )}
                  </div>
                  {settings.listen_public && !settings.has_api_token && !settings.api_token && (
                    <p className="text-[11px] text-amber-300 mt-1">
                      警告：已开启 0.0.0.0 监听但未设置访问令牌，局域网设备可直接调用接口。
                    </p>
                  )}
                </div>

                <div className="space-y-2">
                  <label className="flex items-center gap-2.5 text-xs text-gray-300 cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={Boolean(settings.restrict_local_pdf)}
                      onChange={(e) => setSettings({ ...settings, restrict_local_pdf: e.target.checked })}
                      className="w-4 h-4 accent-blue-600 rounded"
                    />
                    严格限制 read_pdf 仅访问下载沙盒与下方白名单目录（防越权读盘）
                  </label>
                  <label className="block text-xs text-gray-400">
                    允许只读访问的外部 PDF 白名单目录（每行一个路径；开启严格限制或 0.0.0.0 时生效）
                  </label>
                  <textarea
                    rows={3}
                    value={localRootsText}
                    onChange={(e) => setLocalRootsText(e.target.value)}
                    placeholder={"D:/文献\nC:/Users/YourName/Documents/Papers"}
                    className="w-full px-3.5 py-2 bg-gray-950/80 border border-white/[0.1] rounded-xl text-xs font-mono text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500"
                  />
                </div>

                <div className="pt-3 flex items-center justify-between border-t border-white/[0.06]">
                  <span className="text-[11px] text-gray-500 truncate max-w-[320px]" title={settings.config_path}>
                    配置：{settings.config_path}
                  </span>
                  <button
                    type="submit"
                    className="inline-flex items-center gap-2 px-5 py-2 rounded-xl text-xs font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 text-white shadow-lg shadow-blue-600/25 transition-all"
                  >
                    <Save className="w-3.5 h-3.5" />
                    保存设置
                  </button>
                </div>
              </form>

              <div className="lg:col-span-2 glass-card rounded-2xl p-6 space-y-4">
                <div className="flex items-center justify-between">
                  <h2 className="text-sm font-semibold text-gray-100">多协议接入配置</h2>
                  <button
                    onClick={() => setActiveTab("docs")}
                    className="text-[11px] text-emerald-400 hover:text-emerald-300"
                  >
                    查看完整接口文档 →
                  </button>
                </div>
                <div className="space-y-3.5">
                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <span className="text-xs text-gray-400">Streamable HTTP（推荐）</span>
                      <button
                        onClick={() => copyText(mcpConfigs.streamable_http_url || "", "Streamable HTTP URL")}
                        className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                      >
                        <Copy className="w-3 h-3" /> 复制
                      </button>
                    </div>
                    <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-emerald-300 overflow-x-auto">
                      {mcpConfigs.streamable_http_url || "http://127.0.0.1:5000/mcp"}
                    </pre>
                  </div>

                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <span className="text-xs text-gray-400">JSON-RPC 2.0 / SSE</span>
                      <button
                        onClick={() => copyText(mcpConfigs.sse_url || "", "SSE URL")}
                        className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                      >
                        <Copy className="w-3 h-3" /> 复制
                      </button>
                    </div>
                    <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-300 overflow-x-auto">
                      {`${mcpConfigs.jsonrpc_url || "http://127.0.0.1:5000/jsonrpc"}\n${mcpConfigs.sse_url || "http://127.0.0.1:5000/sse"}`}
                    </pre>
                  </div>

                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <span className="text-xs text-gray-400">Antigravity / Cursor / Claude Code (HTTP)</span>
                      <button
                        onClick={() => copyText(mcpConfigs.streamable_http || "", "HTTP MCP JSON")}
                        className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                      >
                        <Copy className="w-3 h-3" /> 复制
                      </button>
                    </div>
                    <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-300 overflow-x-auto">
                      {mcpConfigs.streamable_http || "{}"}
                    </pre>
                  </div>

                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <span className="text-xs text-gray-400">Claude Desktop (stdio 无端口模式)</span>
                      <button
                        onClick={() => copyText(mcpConfigs.stdio || "", "stdio JSON")}
                        className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                      >
                        <Copy className="w-3 h-3" /> 复制
                      </button>
                    </div>
                    <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-300 overflow-x-auto">
                      {mcpConfigs.stdio || "{}"}
                    </pre>
                  </div>
                </div>
              </div>
            </div>
          )}
        </main>
      </div>

      {/* Interactive CAS Challenge Modal */}
      {showChallengeModal && challenge && challenge.kind !== "none" && (
        <AuthChallengeModal
          challenge={challenge}
          onClose={() => setShowChallengeModal(false)}
          onUpdated={(msg, ok) => {
            showToast(msg, ok);
            if (ok) {
              setChallenge(null);
              setShowChallengeModal(false);
            }
            refreshCore();
          }}
        />
      )}

      {/* Toast */}
      {toast && (
        <div
          className={`animate-toast-in fixed bottom-6 right-6 z-50 px-4 py-3 rounded-2xl border shadow-2xl backdrop-blur-xl text-xs font-medium flex items-center gap-2.5 max-w-md ${
            toast.ok
              ? "bg-emerald-950/90 border-emerald-500/40 text-emerald-200"
              : "bg-rose-950/90 border-rose-500/40 text-rose-200"
          }`}
        >
          {toast.ok ? (
            <CheckCircle2 className="w-4 h-4 shrink-0 text-emerald-400" />
          ) : (
            <AlertTriangle className="w-4 h-4 shrink-0 text-rose-400" />
          )}
          <span className="break-words">{toast.text}</span>
        </div>
      )}
    </div>
  );
}
