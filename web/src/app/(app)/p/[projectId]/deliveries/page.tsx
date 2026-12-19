"use client";

import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { useParams } from "next/navigation";
import { Suspense } from "react";
import { DeliveryTable } from "@/components/deliveries";
import { LoadMore, pages } from "@/components/pagination";
import { Button, EmptyState, Field, PageHeader, QueryState, Select, statusLabels } from "@/components/ui";
import { api, unwrap, type DeliveryStatus } from "@/lib/api";
import { useEndpoints } from "@/lib/queries";
import { useFilters } from "@/lib/use-filters";

export default function DeliveriesPage() {
  return (
    <Suspense>
      <Deliveries />
    </Suspense>
  );
}

function Deliveries() {
  const { projectId } = useParams<{ projectId: string }>();
  const { values, apply, active } = useFilters(["status", "endpoint"] as const);
  const endpoints = useEndpoints(projectId);
  const deliveries = useInfiniteQuery({
    queryKey: ["deliveries", projectId, values.status, values.endpoint],
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/projects/{projectId}/deliveries", {
          params: {
            path: { projectId },
            query: { limit: 25, cursor: pageParam, status: (values.status || undefined) as DeliveryStatus | undefined, endpoint_id: values.endpoint || undefined },
          },
        }),
      ),
    getNextPageParam: (last) => last.next_cursor,
    select: pages,
    placeholderData: keepPreviousData,
    // Refreshing a long scrolled list would read every page of it again.
    refetchInterval: (q) => ((q.state.data?.pages.length ?? 0) <= 1 ? 5_000 : false),
  });
  return (
    <>
      <PageHeader title="Deliveries" actions={<Button onClick={() => deliveries.refetch()}>Refresh</Button>}>
        One per event and endpoint, plus replays. Newest first.
      </PageHeader>
      <div role="search" className="mb-5 flex flex-wrap gap-3 *:min-w-52 *:max-sm:w-full">
        <Field label="Status">
          <Select value={values.status} onChange={(e) => apply({ status: e.target.value })}>
            <option value="">All statuses</option>
            {Object.entries(statusLabels).map(([k, label]) => (
              <option key={k} value={k}>
                {label}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Endpoint">
          <Select value={values.endpoint} onChange={(e) => apply({ endpoint: e.target.value })}>
            <option value="">All endpoints</option>
            {endpoints.data?.map((e) => (
              <option key={e.id} value={e.id}>
                {e.name}
              </option>
            ))}
          </Select>
        </Field>
      </div>
      <QueryState
        query={deliveries}
        rows={8}
        empty={{
          when: (d) => d.length === 0,
          show: active ? (
            <EmptyState title="No deliveries match these filters" action={<Button onClick={() => apply({ status: "", endpoint: "" })}>Clear filters</Button>} />
          ) : (
            <EmptyState title="No deliveries yet">
              <p>A delivery is created for each active endpoint when an event is accepted.</p>
            </EmptyState>
          ),
        }}
      >
        {(rows) => <DeliveryTable projectId={projectId} rows={rows} />}
      </QueryState>
      <LoadMore query={deliveries} />
    </>
  );
}
