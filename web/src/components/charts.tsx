"use client";

import { useEffect, useRef, useState } from "react";
import { formatHour, formatInteger } from "@/lib/format";

export type Series = { key: string; label: string; color: string };
export type HourRow = { hour: string } & Record<string, number | string>;

const HEIGHT = 168;
const PAD = { top: 8, right: 4, bottom: 24, left: 40 };

/** Rounds an axis maximum up to a number that divides into clean ticks. */
function niceMax(n: number): number {
  if (n <= 4) return 4;
  const step = 10 ** Math.floor(Math.log10(n / 4));
  const unit = [1, 1.5, 2, 2.5, 5, 10].find((m) => m * step * 4 >= n && Number.isInteger(m * step)) ?? 10;
  return unit * step * 4;
}

/** A column with a rounded data end and a square baseline. */
function column(x: number, y: number, w: number, h: number, rounded: boolean) {
  const r = rounded ? Math.min(4, w / 2, h) : 0;
  return `M${x},${y + h}V${y + r}Q${x},${y} ${x + r},${y}H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + h}Z`;
}

/**
 * Stacked columns per hour, with a readout on hover and arrow keys, and the
 * same numbers as a table. Series stack in the order given.
 */
export function HourlyColumns({ title, rows, series }: { title: string; rows: HourRow[]; series: Series[] }) {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [active, setActive] = useState<number | null>(null);
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const observer = new ResizeObserver(([entry]) => setWidth(Math.floor(entry!.contentRect.width)));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const value = (row: HourRow, key: string) => row[key] as number;
  const total = (row: HourRow) => series.reduce((sum, s) => sum + value(row, s.key), 0);
  const max = niceMax(Math.max(...rows.map(total)));
  const plotW = Math.max(width - PAD.left - PAD.right, 0);
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const band = plotW / rows.length;
  const bar = Math.min(24, Math.max(band - 4, 2));
  const y = (v: number) => PAD.top + plotH - (v / max) * plotH;
  const x = (i: number) => PAD.left + i * band;
  const labelEvery = band * 4 > 52 ? 4 : 6;
  const current = active === null ? undefined : rows[active];

  return (
    <figure className="m-0">
      <figcaption className="mb-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <h3 className="text-sm font-semibold">{title}</h3>
        {series.length > 1 && (
          <ul className="flex flex-wrap gap-x-4 text-sm text-ink-2">
            {series.map((s) => (
              <li key={s.key} className="flex items-center gap-1.5">
                <svg aria-hidden width="10" height="10">
                  <rect width="10" height="10" rx="2.5" fill={s.color} />
                </svg>
                {s.label}
              </li>
            ))}
          </ul>
        )}
      </figcaption>
      <div
        ref={box}
        tabIndex={0}
        role="group"
        aria-label={`${title}. Use the left and right arrow keys to read each hour; the same numbers are in the table below.`}
        className="relative min-h-42"
        onBlur={() => setActive(null)}
        onKeyDown={(e) => {
          const step = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
          if (!step) return;
          e.preventDefault();
          setActive((a) => (a === null ? rows.length - 1 : Math.min(rows.length - 1, Math.max(0, a + step))));
        }}
        onPointerMove={(e) => {
          const i = Math.floor((e.clientX - e.currentTarget.getBoundingClientRect().left - PAD.left) / band);
          setActive(i >= 0 && i < rows.length ? i : null);
        }}
        onPointerLeave={() => setActive(null)}
      >
        {width > 0 && (
          <svg aria-hidden width={width} height={HEIGHT} className="block">
            {[0, 0.25, 0.5, 0.75, 1].map((t) => (
              <g key={t}>
                <line x1={PAD.left} x2={width - PAD.right} y1={Math.round(y(max * t)) + 0.5} y2={Math.round(y(max * t)) + 0.5} stroke="var(--grid)" />
                {t % 0.5 === 0 && (
                  <text x={PAD.left - 8} y={y(max * t) + 4} textAnchor="end" fontSize="12" fill="var(--ink-2)" className="tabular-nums">
                    {max * t >= 10_000 ? `${max * t / 1000}K` : formatInteger(max * t)}
                  </text>
                )}
              </g>
            ))}
            {active !== null && <rect x={x(active)} y={PAD.top} width={band} height={plotH} fill="var(--sunken)" />}
            {rows.map((row, i) => {
              let base = 0;
              const shown = series.filter((s) => value(row, s.key) > 0);
              return (
                <g key={row.hour}>
                  {shown.map((s, n) => {
                    const top = y(base + value(row, s.key));
                    // A 2px gap of surface separates stacked segments.
                    const bottom = y(base) - (n > 0 ? 2 : 0);
                    base += value(row, s.key);
                    return <path key={s.key} d={column(x(i) + (band - bar) / 2, Math.min(top, bottom - 2), bar, Math.max(bottom - top, 2), n === shown.length - 1)} fill={s.color} />;
                  })}
                  {i % labelEvery === 0 && (
                    <text x={x(i) + band / 2} y={HEIGHT - 6} textAnchor="middle" fontSize="12" fill="var(--ink-2)" className="tabular-nums">
                      {formatHour(row.hour)}
                    </text>
                  )}
                </g>
              );
            })}
          </svg>
        )}
        <div aria-live="polite">
          {current && active !== null && (
            <div
              className="pointer-events-none absolute top-0 z-10 w-36 rounded-lg border border-line bg-surface px-3 py-2 text-sm shadow-lg"
              style={{ left: Math.min(Math.max(x(active) + band / 2 - 72, 0), Math.max(width - 144, 0)) }}
            >
              <p className="text-ink-2">{formatHour(current.hour)} UTC</p>
              {series.map((s) => (
                <p key={s.key} className="flex items-center gap-2">
                  <svg aria-hidden width="10" height="4">
                    <rect width="10" height="3" rx="1.5" fill={s.color} />
                  </svg>
                  <strong className="font-semibold tabular-nums">{formatInteger(value(current, s.key))}</strong>
                  <span className="text-ink-2">{s.label.toLowerCase()}</span>
                </p>
              ))}
            </div>
          )}
        </div>
      </div>
      <details className="mt-2">
        <summary className="w-fit text-sm text-ink-2 hover:text-ink">Show as table</summary>
        <table className="mt-2 w-full text-left text-sm">
          <caption className="sr-only">{title}</caption>
          <thead className="text-ink-2">
            <tr>
              <th scope="col" className="py-1 font-medium">Hour (UTC)</th>
              {series.map((s) => (
                <th key={s.key} scope="col" className="py-1 text-right font-medium">{s.label}</th>
              ))}
            </tr>
          </thead>
          <tbody className="tabular-nums">
            {rows.map((r) => (
              <tr key={r.hour} className="border-t border-line">
                <th scope="row" className="py-1 font-normal">{formatHour(r.hour)}</th>
                {series.map((s) => (
                  <td key={s.key} className="py-1 text-right">{formatInteger(value(r, s.key))}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </details>
    </figure>
  );
}
