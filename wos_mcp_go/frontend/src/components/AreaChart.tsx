import { useState } from "react";
import type { ChartDatum } from "../types";

function buildSmoothPath(points: { x: number; y: number }[]): string {
  if (points.length === 0) return "";
  if (points.length === 1) return `M ${points[0].x} ${points[0].y}`;
  let d = `M ${points[0].x} ${points[0].y}`;
  for (let i = 0; i < points.length - 1; i++) {
    const p0 = points[i];
    const p1 = points[i + 1];
    const cx = (p0.x + p1.x) / 2;
    d += ` C ${cx} ${p0.y}, ${cx} ${p1.y}, ${p1.x} ${p1.y}`;
  }
  return d;
}

export function AreaChart({ data }: { data: ChartDatum[] }) {
  const [hovered, setHovered] = useState<number | null>(null);

  if (!data || data.length === 0) {
    return (
      <div className="relative w-full h-40 flex items-center justify-center text-xs text-gray-500">
        暂无趋势数据
      </div>
    );
  }

  const max = Math.max(...data.map((d) => d.value), 100);
  const denom = Math.max(data.length - 1, 1);
  const points = data.map((d, i) => {
    const x = 4 + (i / denom) * 92;
    const y = 84 - (d.value / max) * 70;
    return { x, y, ...d };
  });

  const linePath = buildSmoothPath(points);
  const areaPath = `${linePath} L ${points[points.length - 1].x} 90 L ${points[0].x} 90 Z`;
  const hasAnyValue = data.some((d) => d.value > 0);

  return (
    <div className="relative w-full h-40 select-none">
      {/* Horizontal dashed guide lines */}
      <div className="absolute inset-x-0 top-2 bottom-6 flex flex-col justify-between pointer-events-none">
        {[0, 1, 2, 3].map((idx) => (
          <div key={idx} className="w-full border-t border-dashed border-white/[0.06]" />
        ))}
      </div>

      <svg
        viewBox="0 0 100 100"
        preserveAspectRatio="none"
        className="absolute inset-0 w-full h-full pb-5 overflow-visible"
      >
        <defs>
          <linearGradient id="areaGradV2" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="#38bdf8" stopOpacity="0.34" />
            <stop offset="45%" stopColor="#3b82f6" stopOpacity="0.16" />
            <stop offset="100%" stopColor="#3b82f6" stopOpacity="0.0" />
          </linearGradient>
          <linearGradient id="lineStrokeV2" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stopColor="#60a5fa" />
            <stop offset="50%" stopColor="#3b82f6" />
            <stop offset="100%" stopColor="#22d3ee" />
          </linearGradient>
        </defs>
        <path d={areaPath} fill="url(#areaGradV2)" />
        <path
          d={linePath}
          fill="none"
          stroke="url(#lineStrokeV2)"
          strokeWidth="2"
          strokeLinecap="round"
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
        />
        {points.map((p, i) => (
          <g
            key={i}
            className="cursor-pointer"
            onMouseEnter={() => setHovered(i)}
            onMouseLeave={() => setHovered(null)}
          >
            <circle cx={p.x} cy={p.y} r="6" fill="transparent" />
            {hovered === i && (
              <circle
                cx={p.x}
                cy={p.y}
                r="4"
                fill="rgba(56, 189, 248, 0.24)"
              />
            )}
            <circle
              cx={p.x}
              cy={p.y}
              r={hovered === i ? "2.4" : "1.5"}
              fill={hovered === i ? "#38bdf8" : "#60a5fa"}
              stroke="#030712"
              strokeWidth="0.9"
            />
          </g>
        ))}
      </svg>

      {hovered !== null && hovered < points.length && (
        <div
          className="absolute top-0 -translate-x-1/2 px-2 py-1 rounded-md bg-gray-800/95 border border-white/10 shadow-xl text-[10px] text-gray-100 font-medium tabular-nums pointer-events-none z-10 whitespace-nowrap"
          style={{ left: `${points[hovered].x}%` }}
        >
          {points[hovered].range || points[hovered].label}：{points[hovered].value}%
        </div>
      )}

      {!hasAnyValue && (
        <div className="absolute inset-0 bottom-5 flex items-center justify-center pointer-events-none">
          <span className="px-2.5 py-1 rounded-full bg-gray-900/90 border border-white/[0.06] text-[10px] text-gray-500">
            完成首次请求后生成趋势曲线
          </span>
        </div>
      )}

      <div className="absolute bottom-0 left-0 right-0 flex justify-between px-1">
        {points.map((p, i) => (
          <span
            key={i}
            className={`text-[9px] tabular-nums leading-none transition-colors ${
              hovered === i ? "text-cyan-400 font-medium" : "text-gray-500"
            }`}
          >
            {p.label}
          </span>
        ))}
      </div>
    </div>
  );
}
