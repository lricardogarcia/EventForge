"use client";

import { useInfiniteQuery } from "@tanstack/react-query";
import { useParams } from "next/navigation";
import { LoadMore, pages } from "@/components/pagination";
import { Cell, EmptyState, Id, PageHeader, QueryState, Table, Time } from "@/components/ui";
import { api, unwrap } from "@/lib/api";

const actors: Record<string, string> = { cli: "Server command line", anonymous: "Unknown", user: "User", system: "EventForge" };

export default function AuditPage() {
  const { orgId } = useParams<{ orgId: string }>();
  const log = useInfiniteQuery({
    queryKey: ["audit", orgId],
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap(api.GET("/api/v1/organizations/{orgId}/audit-logs", { params: { path: { orgId }, query: { limit: 50, cursor: pageParam } } })),
    getNextPageParam: (last) => last.next_cursor,
    select: pages,
  });
  return (
    <>
      <PageHeader title="Audit log">Configuration changes, access changes and replays, newest first. Entries cannot be edited or deleted here.</PageHeader>
      <QueryState query={log} rows={8} empty={{ when: (d) => d.length === 0, show: <EmptyState title="Nothing recorded yet" /> }}>
        {(rows) => (
          <Table
            caption="Audit log"
            head={[{ label: "Action" }, { label: "Actor" }, { label: "Resource", hide: "md" }, { label: "Details", hide: "lg" }, { label: "Time (UTC)", hide: "sm" }]}
          >
            {rows.map((e) => (
              <tr key={e.id}>
                <Cell className="break-words">
                  <span className="font-medium">{e.action}</span>
                  <span className="block text-sm text-ink-2 sm:hidden">
                    <Time value={e.occurred_at} />
                  </span>
                </Cell>
                <Cell className="max-lg:wrap-anywhere">{e.actor_label || actors[e.actor_type] || e.actor_type}</Cell>
                <Cell hide="md">
                  {e.resource_type.replaceAll("_", " ")} {e.resource_id && <Id value={e.resource_id} />}
                </Cell>
                <Cell hide="lg" className="max-w-80 text-sm break-words text-ink-2">
                  {Object.entries(e.metadata).map(([k, v]) => (
                    <p key={k}>
                      {k.replaceAll("_", " ")}: {typeof v === "string" ? v : JSON.stringify(v)}
                    </p>
                  ))}
                </Cell>
                <Cell hide="sm">
                  <Time value={e.occurred_at} zone={false} />
                </Cell>
              </tr>
            ))}
          </Table>
        )}
      </QueryState>
      <LoadMore query={log} />
    </>
  );
}
