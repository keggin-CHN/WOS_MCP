import { useState } from "react";
import { Check, Copy, FileCode2, RefreshCw, Terminal } from "lucide-react";
import type { APIDocsPayload } from "../types";

interface Props {
  docs: APIDocsPayload | null;
  onCopy: (text: string, label: string) => void;
  onRefresh: () => void;
}

export function ApiDocsPanel({ docs, onCopy, onRefresh }: Props) {
  const [copiedAll, setCopiedAll] = useState(false);

  if (!docs) {
    return (
      <div className="glass-card rounded-2xl p-10 text-center text-xs text-gray-400">
        正在加载接口文档...
      </div>
    );
  }

  const handleCopyAll = () => {
    onCopy(docs.full_markdown, "完整接口文档与所有协议信息");
    setCopiedAll(true);
    window.setTimeout(() => setCopiedAll(false), 1800);
  };

  return (
    <div className="space-y-6">
      {/* Top action banner */}
      <div className="glass-card rounded-2xl p-5 flex items-center justify-between gap-4 flex-wrap">
        <div className="flex items-center gap-3 min-w-0">
          <div className="w-10 h-10 rounded-xl bg-emerald-500/15 border border-emerald-400/30 flex items-center justify-center shrink-0">
            <FileCode2 className="w-5 h-5 text-emerald-300" />
          </div>
          <div className="min-w-0">
            <h2 className="text-sm font-semibold text-gray-100">
              {docs.app_name} 接口文档
            </h2>
            <p className="text-xs text-gray-400 mt-0.5 truncate">
              当前地址 <code className="text-emerald-300 font-mono">{docs.base_url}</code> ·{" "}
              {docs.protocols.length} 个协议入口 · {docs.tools.length} 个工具 · {docs.resources.length} 个资源
            </p>
          </div>
        </div>
        <div className="flex items-center gap-2.5 shrink-0">
          <button
            onClick={onRefresh}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl text-xs bg-white/[0.05] hover:bg-white/[0.09] border border-white/[0.08] text-gray-200 transition-colors"
          >
            <RefreshCw className="w-3.5 h-3.5" />
            刷新
          </button>
          <button
            onClick={handleCopyAll}
            className="inline-flex items-center gap-2 px-4 py-2 rounded-xl text-xs font-medium bg-gradient-to-r from-emerald-600 to-teal-600 hover:from-emerald-500 hover:to-teal-500 text-white shadow-lg shadow-emerald-600/20 transition-all"
          >
            {copiedAll ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
            {copiedAll ? "已复制全部文档" : "一键复制全部文档"}
          </button>
        </div>
      </div>

      {/* Supported protocols */}
      <div className="glass-card rounded-2xl overflow-hidden">
        <div className="px-6 py-4 border-b border-white/[0.06]">
          <h3 className="text-sm font-semibold text-gray-100">支持协议与接口端点</h3>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="text-left text-gray-400 border-b border-white/[0.06] bg-white/[0.02]">
                <th className="py-3 px-4 font-medium">协议名称</th>
                <th className="py-3 px-4 font-medium">规范</th>
                <th className="py-3 px-4 font-medium">方法</th>
                <th className="py-3 px-4 font-medium">地址 / 命令</th>
                <th className="py-3 px-4 font-medium">说明</th>
                <th className="py-3 px-4 font-medium w-16 text-right">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-white/[0.04]">
              {docs.protocols.map((p) => (
                <tr key={p.id} className="hover:bg-white/[0.02] transition-colors">
                  <td className="py-3 px-4 text-gray-100 font-medium whitespace-nowrap">
                    {p.name}
                    {p.recommended && (
                      <span className="ml-2 px-1.5 py-0.5 rounded text-[10px] bg-emerald-500/15 border border-emerald-400/30 text-emerald-300">
                        推荐
                      </span>
                    )}
                  </td>
                  <td className="py-3 px-4 text-gray-400 whitespace-nowrap">{p.protocol}</td>
                  <td className="py-3 px-4 font-mono text-cyan-300 whitespace-nowrap">{p.method}</td>
                  <td className="py-3 px-4 font-mono text-emerald-300 break-all max-w-[300px]">{p.url}</td>
                  <td className="py-3 px-4 text-gray-400 max-w-[260px]">{p.description}</td>
                  <td className="py-3 px-4 text-right whitespace-nowrap">
                    <button
                      onClick={() => onCopy(p.url, p.name)}
                      className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                    >
                      <Copy className="w-3 h-3" />
                      复制
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      {/* Client config snippets + curl examples */}
      <div className="grid lg:grid-cols-2 gap-6">
        <div className="glass-card rounded-2xl p-6 space-y-4">
          <h3 className="text-sm font-semibold text-gray-100">客户端接入配置</h3>
          {[
            { label: "Streamable HTTP（推荐：Antigravity / Claude Code / Cursor）", key: "streamable_http" },
            { label: "Stdio 轻量无端口模式（Claude Desktop）", key: "stdio" },
            { label: "Codex CLI (TOML)", key: "codex_toml" },
            { label: "Legacy SSE（兼容旧客户端）", key: "sse" },
          ].map((item) => (
            <div key={item.key}>
              <div className="flex items-center justify-between mb-1">
                <span className="text-xs text-gray-400">{item.label}</span>
                <button
                  onClick={() => onCopy(docs.configs[item.key] || "", item.label)}
                  className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-200 overflow-x-auto">
                {docs.configs[item.key] || ""}
              </pre>
            </div>
          ))}
        </div>

        <div className="glass-card rounded-2xl p-6 space-y-4">
          <h3 className="text-sm font-semibold text-gray-100 flex items-center gap-2">
            <Terminal className="w-4 h-4 text-cyan-400" />
            HTTP / JSON-RPC / REST 示例
          </h3>
          {[
            { label: "健康检查 (GET /health)", key: "health" },
            { label: "JSON-RPC 列出工具 (POST /jsonrpc)", key: "jsonrpc_list" },
            { label: "REST 文献检索 (POST /api/search)", key: "rest_search" },
            { label: "REST 通用工具桥 (POST /api/tools/{name})", key: "rest_tool" },
          ].map((item) => (
            <div key={item.key}>
              <div className="flex items-center justify-between mb-1">
                <span className="text-xs text-gray-400">{item.label}</span>
                <button
                  onClick={() => onCopy(docs.examples[item.key] || "", item.label)}
                  className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-emerald-300 overflow-x-auto whitespace-pre-wrap break-all">
                {docs.examples[item.key] || ""}
              </pre>
            </div>
          ))}
          <div>
            <span className="text-xs text-gray-400 block mb-1">命令行启动参数</span>
            <pre className="p-3 bg-gray-950/80 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-300 overflow-x-auto">
              {docs.cli_flags.join("\n")}
            </pre>
          </div>
        </div>
      </div>

      {/* Tools reference */}
      <div className="glass-card rounded-2xl overflow-hidden">
        <div className="px-6 py-4 border-b border-white/[0.06] flex items-center justify-between">
          <h3 className="text-sm font-semibold text-gray-100">MCP 工具清单（实时导出）</h3>
          <span className="text-xs text-gray-500">{docs.tools.length} 个工具</span>
        </div>
        <div className="divide-y divide-white/[0.05]">
          {docs.tools.map((tool) => (
            <div key={tool.name} className="p-5 space-y-2.5">
              <div className="flex items-center justify-between gap-3">
                <code className="text-xs font-semibold text-emerald-300 bg-emerald-500/10 border border-emerald-400/25 px-2 py-0.5 rounded-lg">
                  {tool.name}
                </code>
                <button
                  onClick={() => onCopy(`${docs.base_url}/api/tools/${tool.name}`, `${tool.name} REST 地址`)}
                  className="inline-flex items-center gap-1 text-[11px] text-cyan-400 hover:text-cyan-300"
                >
                  <Copy className="w-3 h-3" /> 复制调用地址
                </button>
              </div>
              <p className="text-xs text-gray-400 leading-relaxed">{tool.description}</p>
              {tool.params.length > 0 && (
                <div className="overflow-x-auto rounded-xl border border-white/[0.06]">
                  <table className="w-full text-[11px]">
                    <thead className="bg-white/[0.02] text-gray-500">
                      <tr className="text-left">
                        <th className="py-1.5 px-3 font-medium">参数</th>
                        <th className="py-1.5 px-3 font-medium">类型</th>
                        <th className="py-1.5 px-3 font-medium">必填</th>
                        <th className="py-1.5 px-3 font-medium">默认</th>
                        <th className="py-1.5 px-3 font-medium">说明</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-white/[0.04]">
                      {tool.params.map((pm) => (
                        <tr key={pm.name}>
                          <td className="py-1.5 px-3 font-mono text-gray-200 whitespace-nowrap">{pm.name}</td>
                          <td className="py-1.5 px-3 font-mono text-cyan-300 whitespace-nowrap">{pm.type}</td>
                          <td className="py-1.5 px-3 whitespace-nowrap">
                            <span className={pm.required ? "text-amber-300" : "text-gray-500"}>
                              {pm.required ? "必填" : "可选"}
                            </span>
                          </td>
                          <td className="py-1.5 px-3 font-mono text-gray-500 whitespace-nowrap">{pm.default || "-"}</td>
                          <td className="py-1.5 px-3 text-gray-400">{pm.description}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          ))}
        </div>
      </div>

      {/* Full copyable markdown preview */}
      <div className="glass-card rounded-2xl p-6 space-y-3">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold text-gray-100">完整 Markdown 文档预览</h3>
          <button
            onClick={handleCopyAll}
            className="inline-flex items-center gap-1.5 text-xs text-emerald-300 hover:text-emerald-200"
          >
            <Copy className="w-3.5 h-3.5" />
            复制全文
          </button>
        </div>
        <pre className="p-4 bg-gray-950/85 border border-white/[0.07] rounded-xl text-[11px] font-mono text-gray-300 max-h-96 overflow-auto whitespace-pre-wrap break-words leading-relaxed">
          {docs.full_markdown}
        </pre>
      </div>
    </div>
  );
}
