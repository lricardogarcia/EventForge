import Link from "next/link";

export function Wordmark() {
  return (
    <Link href="/" className="inline-flex items-center gap-2.5 text-lg font-semibold tracking-tight">
      <svg aria-hidden viewBox="0 0 32 32" className="size-7">
        <rect width="32" height="32" rx="7" fill="var(--ink)" />
        <path d="M8 9h16M8 16h11M8 23h6" stroke="var(--surface)" strokeWidth="3" strokeLinecap="round" />
        <circle cx="23" cy="23" r="3" fill="#f47230" />
      </svg>
      EventForge
    </Link>
  );
}
