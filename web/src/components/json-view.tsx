"use client";

type Json = string | number | boolean | null | Json[] | { [key: string]: Json };

/** Collapsible JSON. Values are rendered as text, never as markup. */
export function JsonView({ value }: { value: unknown }) {
  return (
    <div className="mono overflow-x-auto rounded-lg bg-sunken p-3 leading-6" tabIndex={0} role="region" aria-label="Payload content">
      <Node value={value as Json} depth={0} last />
    </div>
  );
}

function Node({ name, value, depth, last }: { name?: string; value: Json; depth: number; last: boolean }) {
  const key = name !== undefined && <span className="text-accent">{JSON.stringify(name)}: </span>;
  const comma = last ? "" : ",";
  if (value === null || typeof value !== "object") {
    return (
      <div className="pl-4 break-all whitespace-pre-wrap">
        {key}
        {JSON.stringify(value) + comma}
      </div>
    );
  }
  const list = Array.isArray(value);
  const entries: [string, Json][] = list ? value.map((v, i) => [String(i), v]) : Object.entries(value);
  const [open, close] = list ? ["[", "]"] : ["{", "}"];
  if (entries.length === 0) {
    return (
      <div className="pl-4">
        {key}
        {open + close + comma}
      </div>
    );
  }
  return (
    <details open={depth < 3} className="group/node">
      <summary className="list-none [&::-webkit-details-marker]:hidden">
        <span aria-hidden className="inline-block w-4 text-ink-2 in-[details:not([open])>summary]:hidden">
          −
        </span>
        <span aria-hidden className="hidden w-4 text-ink-2 in-[details:not([open])>summary]:inline-block">
          +
        </span>
        {key}
        {open}
        <span className="hidden text-ink-2 in-[details:not([open])>summary]:inline">
          {` ${entries.length} ${entries.length === 1 ? "entry" : "entries"} `}
          <span className="text-ink">{close + comma}</span>
        </span>
      </summary>
      <div className="ml-1.5 border-l border-line pl-2">
        {entries.map(([k, v], i) => (
          <Node key={k} name={list ? undefined : k} value={v} depth={depth + 1} last={i === entries.length - 1} />
        ))}
      </div>
      <div className="pl-4">{close + comma}</div>
    </details>
  );
}
