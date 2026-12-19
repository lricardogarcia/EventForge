"use client";

import { useQuery } from "@tanstack/react-query";
import { useParams } from "next/navigation";
import { DeliveryTable } from "@/components/deliveries";
import { JsonView } from "@/components/json-view";
import { CopyButton, EmptyState, Facts, PageHeader, Panel, QueryState, Time } from "@/components/ui";
import { api, unwrap } from "@/lib/api";

export default function EventPage() {
  const { projectId, eventId } = useParams<{ projectId: string; eventId: string }>();
  const event = useQuery({
    queryKey: ["event", eventId],
    queryFn: () => unwrap(api.GET("/api/v1/projects/{projectId}/events/{eventId}", { params: { path: { projectId, eventId } } })),
    refetchInterval: (q) => (q.state.data?.deliveries.some((d) => !d.completed_at) ? 2_000 : false),
  });
  return (
    <QueryState query={event}>
      {(e) => (
        <>
          <PageHeader title={e.type}>
            Event <code className="break-all">{e.id}</code>
          </PageHeader>
          <div className="grid gap-6">
            <Panel title="Details">
              <Facts
                items={[
                  ["Received", <Time key="received" value={e.received_at} />],
                  ["Occurred", <Time key="occurred" value={e.occurred_at} />],
                  ["External ID", e.external_id ?? "None"],
                ]}
              />
            </Panel>
            <Panel title="Payload" actions={<CopyButton value={JSON.stringify(e.payload, null, 2)} label="Copy JSON" />}>
              <JsonView value={e.payload} />
            </Panel>
            <section aria-labelledby="deliveries" className="grid gap-3">
              <h2 id="deliveries" className="text-base font-semibold">
                Deliveries
              </h2>
              {e.deliveries.length ? (
                <DeliveryTable projectId={projectId} rows={e.deliveries} showEvent={false} />
              ) : (
                <EmptyState title="Not sent anywhere">
                  <p>No endpoint was active when this event was accepted.</p>
                </EmptyState>
              )}
            </section>
          </div>
        </>
      )}
    </QueryState>
  );
}
