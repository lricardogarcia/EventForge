"use client";

import { usePathname, useRouter, useSearchParams } from "next/navigation";

/** Keeps list filters in the address, so that a view can be shared or reloaded. */
export function useFilters<K extends string>(names: readonly K[]) {
  const params = useSearchParams();
  const router = useRouter();
  const path = usePathname();
  const values = Object.fromEntries(names.map((n) => [n, params.get(n) ?? ""])) as Record<K, string>;
  const apply = (next: Partial<Record<K, string>>) => {
    const query = new URLSearchParams(Object.entries<string>({ ...values, ...next }).filter(([, v]) => v));
    router.replace(query.size ? `${path}?${query}` : path, { scroll: false });
  };
  return { values, apply, active: names.some((n) => values[n]) };
}

/** Reads a datetime-local value as UTC, the zone the dashboard displays. */
export function utcInput(value: string): string | undefined {
  const date = new Date(`${value}Z`);
  return value && !Number.isNaN(date.getTime()) ? date.toISOString() : undefined;
}
