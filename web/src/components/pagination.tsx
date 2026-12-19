"use client";

import { Button, FormError } from "./ui";

/** Flattens the pages of an infinite query. */
export const pages = <T,>(d: { pages: { data: T[] }[] }): T[] => d.pages.flatMap((p) => p.data);

export function LoadMore({ query }: {
  query: { hasNextPage: boolean; isFetchingNextPage: boolean; isFetchNextPageError: boolean; error: unknown; fetchNextPage: () => unknown };
}) {
  if (!query.hasNextPage) return null;
  return (
    <div className="mt-4 grid justify-items-center gap-3">
      {query.isFetchNextPageError && <FormError error={query.error} />}
      <Button busy={query.isFetchingNextPage} onClick={() => query.fetchNextPage()}>
        Load older
      </Button>
    </div>
  );
}
