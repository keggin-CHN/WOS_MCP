import { useEffect, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Image as ImageIcon,
  Laptop,
  Loader2,
  RefreshCw,
  Send,
  ShieldCheck,
  Smartphone,
  X,
} from "lucide-react";
import { getApp } from "../api";
import type { AuthChallenge } from "../types";

interface Props {
  challenge: AuthChallenge;
  onClose: () => void;
  onUpdated: (msg: string, ok: boolean) => void;
}

export function AuthChallengeModal({ challenge, onClose, onUpdated }: Props) {
  const [code, setCode] = useState("");
  const [phoneInput, setPhoneInput] = useState(challenge.phone || "");
  const [submitting, setSubmitting] = useState(false);
  const [sending, setSending] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [cooldown, setCooldown] = useState(0);
  const [feedback, setFeedback] = useState<{ text: string; ok: boolean } | null>(
    challenge.message ? { text: challenge.message, ok: challenge.dynamic_sent } : null
  );

  useEffect(() => {
    setCode("");
    setCooldown(0);
    setPhoneInput(challenge.phone || "");
  }, [challenge.id, challenge.kind, challenge.phone]);

  useEffect(() => {
    if (challenge.message) {
      setFeedback({ text: challenge.message, ok: challenge.dynamic_sent });
    }
  }, [challenge.id, challenge.kind, challenge.message, challenge.dynamic_sent]);

  useEffect(() => {
    if (cooldown <= 0) return;
    const t = window.setTimeout(() => setCooldown((c) => Math.max(0, c - 1)), 1000);
    return () => window.clearTimeout(t);
  }, [cooldown]);

  const isDynamic = challenge.kind === "dynamic_code";
  const isCaptcha = challenge.kind === "captcha";
  const isDeviceTrust = challenge.kind === "device_trust";
  const serviceLabel =
    challenge.service === "all"
      ? "WoS + CNKI 统一认证"
      : challenge.service === "cnki"
      ? "CNKI 中国知网"
      : "Web of Science";

  async function handleSendDynamic() {
    setSending(true);
    setFeedback(null);
    try {
      const res = await getApp().SendDynamicCodeWithPhone(phoneInput.trim());
      if (res.ok) {
        const hint = res.mobile
          ? `${res.message || "动态码已发送"}（${res.mobile}）`
          : res.message || "动态码已发送";
        setFeedback({ text: hint, ok: true });
        setCooldown(60);
      } else {
        setFeedback({ text: res.message || "发送失败", ok: false });
      }
    } catch (err) {
      setFeedback({ text: String(err), ok: false });
    } finally {
      setSending(false);
    }
  }

  async function handleRefreshCaptcha() {
    setRefreshing(true);
    try {
      const res = await getApp().RefreshCaptcha();
      if (!res.ok) {
        setFeedback({ text: res.message || "刷新验证码失败", ok: false });
      }
    } catch (err) {
      setFeedback({ text: String(err), ok: false });
    } finally {
      setRefreshing(false);
    }
  }

  async function handleDeviceTrust(trust: boolean) {
    setSubmitting(true);
    setFeedback(null);
    try {
      const res = await getApp().SubmitDeviceTrust(trust);
      if (res.ok) {
        onUpdated(res.message, true);
      } else if (res.challenge) {
        setFeedback({ text: res.message, ok: false });
      } else {
        setFeedback({ text: res.message, ok: false });
        onUpdated(res.message, false);
      }
    } catch (err) {
      setFeedback({ text: String(err), ok: false });
    } finally {
      setSubmitting(false);
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!code.trim()) {
      setFeedback({ text: isDynamic ? "请输入收到的动态码" : "请输入图形验证码", ok: false });
      return;
    }
    setSubmitting(true);
    setFeedback(null);
    try {
      const res = isDynamic
        ? await getApp().SubmitDynamicCode(code.trim())
        : await getApp().SubmitCaptcha(code.trim());
      if (res.ok) {
        onUpdated(res.message, true);
      } else if (res.challenge) {
        setFeedback({ text: res.message, ok: false });
        setCode("");
      } else {
        setFeedback({ text: res.message, ok: false });
        onUpdated(res.message, false);
      }
    } catch (err) {
      setFeedback({ text: String(err), ok: false });
    } finally {
      setSubmitting(false);
    }
  }

  async function handleCancel() {
    try {
      await getApp().CancelChallenge();
    } catch {
      // ignore
    }
    onClose();
  }

  const steps = [
    { label: "CAS 握手", done: true, active: false },
    { label: "账密/图形码", done: isDynamic || isDeviceTrust, active: isCaptcha },
    { label: isDeviceTrust ? "设备信任" : "二次认证", done: false, active: isDynamic || isDeviceTrust },
    { label: "换取凭证", done: false, active: false },
  ];

  const headerTitle = isDeviceTrust
    ? "检测到新的登录设备"
    : isDynamic
    ? "统一认证二次验证（动态码）"
    : "统一认证图形验证码";

  return (
    <div className="fixed inset-0 z-50 bg-black/75 backdrop-blur-md flex items-center justify-center p-4">
      <div className="animate-modal-in w-full max-w-lg rounded-2xl glass-card overflow-hidden">
        {/* Header */}
        <div className="flex items-center justify-between px-6 py-4 border-b border-white/[0.06]">
          <div className="flex items-center gap-3">
            <div className="w-10 h-10 rounded-xl bg-gradient-to-br from-amber-500/25 to-orange-500/10 border border-amber-400/30 flex items-center justify-center">
              {isDeviceTrust ? (
                <Laptop className="w-5 h-5 text-amber-300" />
              ) : isDynamic ? (
                <Smartphone className="w-5 h-5 text-amber-300" />
              ) : (
                <ImageIcon className="w-5 h-5 text-amber-300" />
              )}
            </div>
            <div>
              <h2 className="text-sm font-semibold text-gray-100">{headerTitle}</h2>
              <p className="text-xs text-gray-400 mt-0.5">{serviceLabel}</p>
            </div>
          </div>
          <button
            onClick={handleCancel}
            className="p-1.5 rounded-lg text-gray-400 hover:bg-white/[0.07] hover:text-gray-200 transition-colors"
            title="取消验证"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Step pipeline */}
        <div className="px-6 pt-5 pb-1">
          <div className="flex items-center justify-between gap-2">
            {steps.map((s, idx) => (
              <div key={s.label} className="flex-1 flex flex-col items-center">
                <div className="flex items-center w-full">
                  {idx > 0 && (
                    <div
                      className={`h-0.5 flex-1 rounded-full ${
                        s.done || s.active ? "bg-gradient-to-r from-blue-500 to-cyan-400" : "bg-white/[0.08]"
                      }`}
                    />
                  )}
                  <div
                    className={`w-6 h-6 rounded-full flex items-center justify-center text-[10px] font-semibold shrink-0 border transition-colors ${
                      s.done
                        ? "bg-emerald-500/20 border-emerald-400/40 text-emerald-300"
                        : s.active
                        ? "bg-gradient-to-br from-blue-500 to-indigo-600 border-blue-400/60 text-white shadow-md shadow-blue-600/30"
                        : "bg-gray-800/80 border-white/[0.08] text-gray-500"
                    }`}
                  >
                    {s.done ? <CheckCircle2 className="w-3.5 h-3.5" /> : idx + 1}
                  </div>
                  {idx < steps.length - 1 && (
                    <div
                      className={`h-0.5 flex-1 rounded-full ${
                        s.done ? "bg-gradient-to-r from-blue-500 to-cyan-400" : "bg-white/[0.08]"
                      }`}
                    />
                  )}
                </div>
                <span
                  className={`mt-1.5 text-[10px] whitespace-nowrap ${
                    s.active ? "text-blue-300 font-medium" : s.done ? "text-emerald-300" : "text-gray-500"
                  }`}
                >
                  {s.label}
                </span>
              </div>
            ))}
          </div>
        </div>

        {/* Body */}
        {isDeviceTrust ? (
          <div className="p-6 space-y-4">
            <div className="rounded-xl bg-gray-950/60 border border-white/[0.06] p-4 space-y-2.5 text-center">
              <div className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full bg-emerald-500/15 border border-emerald-400/30 text-[11px] font-medium text-emerald-300">
                <CheckCircle2 className="w-3.5 h-3.5" />
                身份密码校验已通过
              </div>
              <p className="text-sm font-medium text-gray-100">
                当前客户端首次登录，请选择本次登录方式
              </p>
              <p className="text-xs text-gray-400 leading-relaxed">
                在个人常用电脑上建议选择「设为可信任设备」，客户端会加密保存设备 Cookie，后续登录不再重复弹出。
              </p>
            </div>

            {feedback && !feedback.ok && (
              <div className="flex items-start gap-2.5 px-3.5 py-2.5 rounded-lg text-xs border bg-amber-900/25 border-amber-700/50 text-amber-200">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-400" />
                <span>{feedback.text}</span>
              </div>
            )}

            <div className="flex items-center justify-end gap-2.5 pt-1">
              <button
                type="button"
                disabled={submitting}
                onClick={() => handleDeviceTrust(false)}
                className="px-4 py-2.5 rounded-xl text-xs font-medium bg-gray-800/80 hover:bg-gray-700 text-gray-200 border border-white/[0.08] disabled:opacity-50 transition-colors"
              >
                仅登录一次
              </button>
              <button
                type="button"
                disabled={submitting}
                onClick={() => handleDeviceTrust(true)}
                className="inline-flex items-center gap-2 px-5 py-2.5 rounded-xl text-xs font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 text-white shadow-lg shadow-blue-600/25 disabled:opacity-50 transition-all"
              >
                {submitting && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                设为可信任设备
              </button>
            </div>
          </div>
        ) : (
          <form onSubmit={handleSubmit} className="p-6 space-y-4">
            {feedback && (
              <div
                className={`flex items-start gap-2.5 px-3.5 py-2.5 rounded-xl text-xs border ${
                  feedback.ok
                    ? "bg-emerald-900/25 border-emerald-700/50 text-emerald-200"
                    : "bg-amber-900/25 border-amber-700/50 text-amber-200"
                }`}
              >
                {feedback.ok ? (
                  <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5 text-emerald-400" />
                ) : (
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-400" />
                )}
                <span className="leading-relaxed">{feedback.text}</span>
              </div>
            )}

            {isDynamic && (
              <div className="bg-gray-950/60 border border-white/[0.06] rounded-xl p-4 space-y-3">
                <p className="text-xs text-gray-400 leading-relaxed">
                  {challenge.event_id === "doubleSubmit"
                    ? "学校统一认证触发了双因素短信验证（doubleSubmit）。验证通过后将自动继续登录 WoS 与 CNKI。"
                    : "学校统一认证触发了短信 / 企业微信 / 今日校园动态验证码。验证一次后，客户端将复用 CASTGC 自动完成 WoS 与 CNKI 登录。"}
                </p>
                {challenge.phone ? (
                  <div className="flex items-center justify-between px-3.5 py-2 bg-gray-950/80 border border-white/[0.08] rounded-lg text-xs">
                    <span className="text-gray-400">绑定手机号</span>
                    <span className="font-mono text-gray-100">{challenge.phone}</span>
                  </div>
                ) : challenge.need_phone_input ? (
                  <div className="space-y-1">
                    <label className="block text-[11px] text-gray-400">
                      接收短信手机号（请填写绑定手机号）
                    </label>
                    <input
                      type="text"
                      value={phoneInput}
                      onChange={(e) => setPhoneInput(e.target.value)}
                      placeholder="请输入 11 位绑定手机号"
                      className="w-full px-3.5 py-2 bg-gray-950/90 border border-white/[0.1] rounded-lg text-xs font-mono text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500"
                    />
                  </div>
                ) : null}
                <div className="flex items-center gap-2.5">
                  <button
                    type="button"
                    onClick={handleSendDynamic}
                    disabled={sending || cooldown > 0}
                    className="inline-flex items-center gap-2 px-4 py-2 rounded-xl text-xs font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 disabled:from-gray-800 disabled:to-gray-800 disabled:text-gray-500 text-white shadow-md shadow-blue-600/20 transition-all"
                  >
                    {sending ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Send className="w-3.5 h-3.5" />}
                    {cooldown > 0 ? `重新发送 (${cooldown}s)` : "发送动态码"}
                  </button>
                  {challenge.code_field && (
                    <span className="text-[10px] font-mono text-gray-500 truncate max-w-[160px]">
                      {challenge.event_id || "submit"} · {challenge.code_field}
                    </span>
                  )}
                </div>
              </div>
            )}

            {isCaptcha && (
              <div className="bg-gray-950/60 border border-white/[0.06] rounded-xl p-4 flex items-center justify-between gap-4">
                <div className="bg-white rounded-xl overflow-hidden h-14 min-w-[150px] flex items-center justify-center px-2 shadow-inner">
                  {challenge.captcha_image ? (
                    <img src={challenge.captcha_image} alt="CAS Captcha" className="h-12 object-contain" />
                  ) : (
                    <span className="text-xs text-gray-500">暂无图片</span>
                  )}
                </div>
                <button
                  type="button"
                  onClick={handleRefreshCaptcha}
                  disabled={refreshing}
                  className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl text-xs bg-gray-800/80 border border-white/[0.08] text-gray-200 hover:bg-gray-700 transition-colors"
                >
                  <RefreshCw className={`w-3.5 h-3.5 ${refreshing ? "animate-spin" : ""}`} />
                  换一张
                </button>
              </div>
            )}

            <div>
              <label className="block text-xs font-medium text-gray-400 mb-1.5">
                {isDynamic ? "动态验证码" : "图中字符"}
              </label>
              <input
                type="text"
                autoFocus
                value={code}
                onChange={(e) => setCode(e.target.value)}
                placeholder={isDynamic ? "请输入收到的动态码" : "请输入图中验证码"}
                className="w-full px-4 py-2.5 bg-gray-950/90 border border-white/[0.1] rounded-xl text-sm font-mono tracking-widest text-gray-100 placeholder-gray-600 focus:outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 transition-all"
              />
            </div>

            <div className="flex items-center justify-end gap-2.5 pt-2">
              <button
                type="button"
                onClick={handleCancel}
                className="px-4 py-2 rounded-xl text-xs font-medium bg-gray-800/80 hover:bg-gray-700 text-gray-300 border border-white/[0.08] transition-colors"
              >
                取消
              </button>
              <button
                type="submit"
                disabled={submitting || !code.trim()}
                className="inline-flex items-center gap-2 px-5 py-2 rounded-xl text-xs font-medium bg-gradient-to-r from-blue-600 to-indigo-600 hover:from-blue-500 hover:to-indigo-500 disabled:opacity-50 text-white shadow-lg shadow-blue-600/25 transition-all"
              >
                {submitting && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                验证并继续登录
              </button>
            </div>
          </form>
        )}
      </div>
    </div>
  );
}
