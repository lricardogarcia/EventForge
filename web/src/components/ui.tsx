"use client";

import { AlertTriangle, Check, CheckCircle2, CircleX, Clock, Copy, Info, LoaderCircle, MailX, RotateCcw, X } from "lucide-react";
import Link from "next/link";
import { createContext, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type ComponentProps, type ReactNode } from "react";
import { asApiError, type ApiError, type DeliveryStatus } from "@/lib/api";
import { formatTime, shortId } from "@/lib/format";

export const cx = (...parts: (string | false | null | undefined)[]) => parts.filter(Boolean).join(" ");

// ---- Actions

const buttonStyles = {
  base: "inline-flex min-h-10 items-center justify-center gap-2 rounded-lg py-2 text-sm font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-55",
  primary: "px-4 bg-ink text-surface hover:not-disabled:opacity-85",
  secondary: "px-4 border border-control bg-surface text-ink hover:not-disabled:bg-sunken",
  danger: "px-4 border border-bad bg-surface text-bad hover:not-disabled:bg-bad-wash",
  quiet: "px-2 text-ink-2 hover:not-disabled:bg-sunken hover:not-disabled:text-ink",
};
type Variant = "primary" | "secondary" | "danger" | "quiet";

export function Button({ variant = "secondary", busy, className, children, ...props }: ComponentProps<"button"> & { variant?: Variant; busy?: boolean }) {
  return (
    <button type="button" {...props} disabled={props.disabled || busy} aria-busy={busy || undefined} className={cx(buttonStyles.base, buttonStyles[variant], className)}>
      {busy && <LoaderCircle aria-hidden className="size-4 animate-spin" />}
      {children}
    </button>
  );
}

export function ButtonLink({ variant = "secondary", className, ...props }: ComponentProps<typeof Link> & { variant?: Variant }) {
  return <Link {...props} className={cx(buttonStyles.base, buttonStyles[variant], className)} />;
}

export function CopyButton({ value, label = "Copy", variant = "secondary" }: { value: string; label?: string; variant?: Variant }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle");
  useEffect(() => {
    if (state === "idle") return;
    const t = setTimeout(() => setState("idle"), 2500);
    return () => clearTimeout(t);
  }, [state]);
  return (
    <Button
      variant={variant}
      onClick={() => {
        // The clipboard API only exists on secure origins.
        const done = navigator.clipboard?.writeText(value) ?? Promise.reject(new Error("unsupported"));
        done.then(() => setState("copied"), () => setState("failed"));
      }}
    >
      {state === "copied" ? <Check aria-hidden className="size-4" /> : <Copy aria-hidden className="size-4" />}
      <span aria-live="polite">{state === "copied" ? "Copied" : state === "failed" ? "Select and copy it" : label}</span>
    </Button>
  );
}

// ---- Forms

const FieldContext = createContext<{ id: string; describedBy?: string; invalid?: boolean }>({ id: "" });

export function Field({ label, hint, error, children }: { label: string; hint?: ReactNode; error?: string; children: ReactNode }) {
  const id = useId();
  const describedBy = cx(error && `${id}-error`, !!hint && `${id}-hint`) || undefined;
  return (
    <div className="grid gap-1.5">
      <label htmlFor={id} className="text-sm font-semibold">
        {label}
      </label>
      <FieldContext value={{ id, describedBy, invalid: !!error }}>{children}</FieldContext>
      {error && (
        <p id={`${id}-error`} className="text-sm text-bad">
          {error}
        </p>
      )}
      {hint && (
        <p id={`${id}-hint`} className="text-sm text-ink-2">
          {hint}
        </p>
      )}
    </div>
  );
}

const control = "w-full min-w-0 rounded-lg border bg-surface px-3 text-ink placeholder:text-ink-2 disabled:opacity-60";

export function Input(props: ComponentProps<"input">) {
  const f = useContext(FieldContext);
  return (
    <input
      id={f.id}
      aria-describedby={f.describedBy}
      aria-invalid={f.invalid || undefined}
      {...props}
      className={cx(control, "min-h-10", f.invalid ? "border-bad" : "border-control", props.className)}
    />
  );
}

export function Select(props: ComponentProps<"select">) {
  const f = useContext(FieldContext);
  return <select id={f.id} aria-describedby={f.describedBy} {...props} className={cx(control, "min-h-10 border-control", props.className)} />;
}

/** The message for one field of a rejected request. */
export const fieldError = (error: unknown, field: string) => {
  const e = error ? asApiError(error) : undefined;
  return e?.field === field ? (e.reason ?? e.message) : undefined;
};

/** Shows a failed request unless one of the form's fields already does. */
export function FormError({ error, fields = [] }: { error: unknown; fields?: string[] }) {
  if (!error) return null;
  const e = asApiError(error);
  if (e.field && fields.includes(e.field)) return null;
  return <Alert tone="bad">{describe(e)}</Alert>;
}

function describe(e: ApiError): ReactNode {
  return (
    <>
      {e.message}
      {e.requestId && (
        <span className="mt-1 block text-sm text-ink-2">
          Request ID <code className="break-all">{e.requestId}</code>
        </span>
      )}
    </>
  );
}

// ---- Feedback

const tones = {
  bad: { box: "border-bad bg-bad-wash", icon: <CircleX aria-hidden className="mt-0.5 size-5 shrink-0 text-bad" /> },
  warn: { box: "border-warn bg-warn-wash", icon: <AlertTriangle aria-hidden className="mt-0.5 size-5 shrink-0 text-warn" /> },
  good: { box: "border-good bg-good-wash", icon: <CheckCircle2 aria-hidden className="mt-0.5 size-5 shrink-0 text-good" /> },
  info: { box: "border-accent bg-accent-wash", icon: <Info aria-hidden className="mt-0.5 size-5 shrink-0 text-accent" /> },
};

export function Alert({ tone, title, children }: { tone: keyof typeof tones; title?: string; children?: ReactNode }) {
  return (
    <div role={tone === "bad" ? "alert" : "status"} className={cx("flex gap-3 rounded-lg border p-3", tones[tone].box)}>
      {tones[tone].icon}
      <div className="min-w-0">
        {title && <p className="font-semibold">{title}</p>}
        {children}
      </div>
    </div>
  );
}

/** Covers the loading, error and empty states of one query. */
export function QueryState<T>({ query, children, empty, rows = 4 }: {
  query: { data: T | undefined; error: unknown; isPending: boolean; refetch: () => unknown };
  children: (data: T) => ReactNode;
  empty?: { when: (data: T) => boolean; show: ReactNode };
  rows?: number;
}) {
  if (query.data !== undefined) {
    const stale = query.error ? (
      <div className="mb-4">
        <Alert tone="warn">These figures may be out of date. {asApiError(query.error).message}</Alert>
      </div>
    ) : null;
    return (
      <>
        {stale}
        {empty?.when(query.data) ? empty.show : children(query.data)}
      </>
    );
  }
  if (query.error) {
    const e = asApiError(query.error);
    return (
      <div className="grid justify-items-start gap-3">
        <Alert tone="bad" title={e.status === 404 ? "Not found" : e.status === 403 ? "Not available for your role" : "Could not load this"}>
          {describe(e)}
        </Alert>
        {e.status !== 404 && e.status !== 403 && <Button onClick={() => query.refetch()}>Try again</Button>}
      </div>
    );
  }
  return (
    <div role="status" className="grid gap-3">
      <span className="sr-only">Loading</span>
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="h-11 animate-pulse rounded-lg bg-sunken" />
      ))}
    </div>
  );
}

export function EmptyState({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="grid justify-items-start gap-3 rounded-xl border border-dashed border-control p-6">
      <h2 className="text-lg font-semibold">{title}</h2>
      {children && <div className="grid max-w-prose gap-3 text-ink-2">{children}</div>}
      {action}
    </div>
  );
}

// ---- Layout

export function PageHeader({ title, children, actions }: { title: string; children?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="mb-6 flex flex-wrap items-start justify-between gap-x-6 gap-y-4">
      <title>{`${title} · EventForge`}</title>
      <div className="min-w-0">
        <h1 className="text-2xl font-semibold tracking-tight break-words">{title}</h1>
        {children && <div className="mt-1 max-w-prose text-ink-2">{children}</div>}
      </div>
      {actions && <div className="flex flex-wrap gap-2">{actions}</div>}
    </header>
  );
}

export function Panel({ title, children, actions, className }: { title?: string; children: ReactNode; actions?: ReactNode; className?: string }) {
  return (
    <section className={cx("min-w-0 rounded-xl border border-line bg-surface p-4 sm:p-5", className)}>
      {title && (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-base font-semibold">{title}</h2>
          {actions}
        </div>
      )}
      {children}
    </section>
  );
}

export function Facts({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="grid gap-x-6 gap-y-4 sm:grid-cols-2 lg:grid-cols-3">
      {items.map(([k, v]) => (
        <div key={k} className="min-w-0">
          <dt className="text-sm text-ink-2">{k}</dt>
          <dd className="mt-0.5 break-words">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Tables keep their semantics on phones: secondary columns hide, the rest fits. */
export function Table({ caption, head, children }: { caption: string; head: { label: string; hide?: "sm" | "md" | "lg"; numeric?: boolean }[]; children: ReactNode }) {
  return (
    <div className="overflow-hidden rounded-xl border border-line bg-surface">
      <table className="w-full text-left">
        <caption className="sr-only">{caption}</caption>
        <thead className="border-b border-line text-sm text-ink-2">
          <tr>
            {head.map((h) => (
              <th key={h.label} scope="col" className={cx("px-3 py-2.5 font-medium sm:px-4", h.hide && hideBelow[h.hide], h.numeric && "text-right")}>
                {h.label}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-line">{children}</tbody>
      </table>
    </div>
  );
}

const hideBelow = { sm: "max-sm:hidden", md: "max-md:hidden", lg: "max-lg:hidden" };

export function Cell({ hide, numeric, className, children }: { hide?: "sm" | "md" | "lg"; numeric?: boolean; className?: string; children: ReactNode }) {
  return <td className={cx("px-3 py-3 align-top sm:px-4", hide && hideBelow[hide], numeric && "text-right tabular-nums", className)}>{children}</td>;
}

export const textLink = "font-medium text-accent underline decoration-1 underline-offset-3 hover:decoration-2";

/** A timestamp in UTC. The zone is spelled out unless a column header names it. */
export function Time({ value, zone = true }: { value: string | null; zone?: boolean }) {
  if (!value) return <>–</>;
  return (
    <time dateTime={value} className="tabular-nums">
      {formatTime(value)}
      {zone && " UTC"}
    </time>
  );
}

/** The tail of an identifier: UUIDv7 values created together share their head. */
export function Id({ value }: { value: string }) {
  return (
    <code title={value} className="whitespace-nowrap">
      <span aria-hidden>…{shortId(value)}</span>
      <span className="sr-only">{value}</span>
    </code>
  );
}

export const statusLabels: Record<DeliveryStatus, string> = {
  queued: "Queued",
  processing: "Processing",
  retry_scheduled: "Retry scheduled",
  succeeded: "Succeeded",
  failed_terminal: "Failed",
  dead_lettered: "Dead-lettered",
};

const statusIcons: Record<DeliveryStatus, [typeof Clock, string]> = {
  queued: [Clock, "text-ink-2"],
  processing: [LoaderCircle, "text-accent"],
  retry_scheduled: [RotateCcw, "text-warn"],
  succeeded: [CheckCircle2, "text-good"],
  failed_terminal: [CircleX, "text-bad"],
  dead_lettered: [MailX, "text-bad"],
};

export function Status({ value }: { value: DeliveryStatus }) {
  const [Icon, color] = statusIcons[value];
  return (
    <span className="inline-flex items-center gap-1.5 font-medium">
      <Icon aria-hidden className={cx("size-4 shrink-0", color)} />
      {statusLabels[value]}
    </span>
  );
}

// ---- Dialog

/**
 * Modal built on <dialog>, which provides the focus trap, the Escape key and
 * the return of focus. `locked` disables dismissal for content shown only once.
 */
export function Dialog({ title, onClose, locked, children }: { title: string; onClose: () => void; locked?: boolean; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  // A layout effect closes the dialog while it is still in the document, which
  // is what lets the browser hand focus back to the button that opened it.
  useLayoutEffect(() => {
    const d = ref.current;
    d?.showModal();
    // Start at the first field of a form rather than at the close button.
    d?.querySelector<HTMLElement>("form input")?.focus();
    return () => d?.close();
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={id}
      onCancel={(e) => {
        e.preventDefault();
        if (!locked) onClose();
      }}
      className="m-auto w-[min(34rem,calc(100vw-1.5rem))] rounded-2xl border border-line bg-surface p-5 text-ink sm:p-6"
    >
      <div className="mb-4 flex items-start justify-between gap-4">
        <h2 id={id} className="text-lg font-semibold">
          {title}
        </h2>
        {!locked && (
          <Button variant="quiet" aria-label="Close" onClick={onClose} className="-mt-1.5 -mr-2">
            <X aria-hidden className="size-5" />
          </Button>
        )}
      </div>
      {children}
    </dialog>
  );
}

export function DialogActions({ children }: { children: ReactNode }) {
  return <div className="mt-6 flex flex-wrap justify-end gap-2">{children}</div>;
}

/** Shows a credential exactly once; it cannot be fetched again. */
export function SecretDialog({ title, name, secret, onClose, children }: { title: string; name: string; secret: string; onClose: () => void; children?: ReactNode }) {
  const [stored, setStored] = useState(false);
  return (
    <Dialog title={title} onClose={onClose} locked>
      <div className="grid gap-4">
        <Alert tone="warn" title="Copy it now">
          This is the only time the {name} is shown. EventForge cannot display it again.
        </Alert>
        <code data-testid="secret" className="block rounded-lg bg-sunken p-3 break-all select-all">
          {secret}
        </code>
        <div className="justify-self-start">
          <CopyButton value={secret} label={`Copy ${name}`} />
        </div>
        {children}
        <label className="flex items-center gap-2.5">
          <input type="checkbox" className="size-4.5 accent-ink" checked={stored} onChange={(e) => setStored(e.target.checked)} />I stored it in a safe place
        </label>
      </div>
      <DialogActions>
        <Button variant="primary" disabled={!stored} onClick={onClose}>
          Done
        </Button>
      </DialogActions>
    </Dialog>
  );
}
