"use client";

import { MutationCache, QueryCache, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { asApiError } from "@/lib/api";
import { loadPage } from "@/lib/navigate";

/** Sends people whose session ended to the sign-in page, and back afterwards. */
function onError(error: unknown) {
  if (asApiError(error).status === 401 && window.location.pathname !== "/login") {
    const next = window.location.pathname + window.location.search;
    loadPage(`/login?next=${encodeURIComponent(next)}`);
  }
}

export function Providers({ children }: { children: ReactNode }) {
  const [client] = useState(
    () =>
      new QueryClient({
        queryCache: new QueryCache({ onError }),
        mutationCache: new MutationCache({ onError }),
        defaultOptions: {
          queries: {
            staleTime: 2_000,
            retry: (count, e) => count < 2 && [0, 429, 503].includes(asApiError(e).status),
          },
        },
      }),
  );
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
