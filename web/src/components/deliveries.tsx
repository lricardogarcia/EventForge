"use client";

import Link from "next/link";
import type { Delivery } from "@/lib/api";
import { Cell, Id, Status, Table, textLink, Time } from "./ui";

export function DeliveryTable({ projectId, rows, showEvent = true }: { projectId: string; rows: Delivery[]; showEvent?: boolean }) {
  return (
    <Table
      caption="Deliveries"
      head={[
        { label: "Delivery" },
        ...(showEvent ? [{ label: "Event type", hide: "md" as const }] : []),
        { label: "Endpoint", hide: "sm" },
        { label: "Status" },
        { label: "Attempts", hide: "lg", numeric: true },
        { label: "Created (UTC)", hide: "lg" },
      ]}
    >
      {rows.map((d) => (
        <tr key={d.id}>
          <Cell>
            <Link href={`/p/${projectId}/deliveries/${d.id}`} className={textLink}>
              <Id value={d.id} />
            </Link>
            {d.replay_of_delivery_id && <span className="block text-sm text-ink-2">Replay</span>}
          </Cell>
          {showEvent && (
            <Cell hide="md" className="break-words">
              {d.event_type}
            </Cell>
          )}
          <Cell hide="sm" className="break-words">
            {d.endpoint_name}
          </Cell>
          <Cell>
            <Status value={d.status} />
          </Cell>
          <Cell hide="lg" numeric>
            {d.attempt_count} of {d.max_attempts}
          </Cell>
          <Cell hide="lg">
            <Time value={d.created_at} zone={false} />
          </Cell>
        </tr>
      ))}
    </Table>
  );
}
