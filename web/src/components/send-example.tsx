"use client";

import { useSyncExternalStore } from "react";
import { CopyButton } from "./ui";

const never = () => () => {};

/** A ready-to-run request for this very project. */
export function SendExample({ projectId }: { projectId: string }) {
  const origin = useSyncExternalStore(never, () => window.location.origin, () => "");
  const command = `curl -X POST ${origin}/api/v1/projects/${projectId}/events -H "Authorization: Bearer YOUR_API_KEY" -H "Content-Type: application/json" -H "Idempotency-Key: order-1001" -d '{"type":"order.created","payload":{"order_id":"1001"}}'`;
  return (
    <div className="grid justify-items-start gap-2">
      <pre className="w-full rounded-lg bg-sunken p-3 break-words whitespace-pre-wrap text-ink">{command}</pre>
      <CopyButton value={command} label="Copy command" />
    </div>
  );
}
