"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CheckCircle2, CircleHelp, CircleX, LoaderCircle } from "lucide-react";
import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useState } from "react";
import { Alert, Button, Dialog, DialogActions, EmptyState, Facts, FormError, Id, PageHeader, Panel, QueryState, Status, textLink, Time } from "@/components/ui";
import { api, unwrap, type Schemas } from "@/lib/api";
import { formatBytes, formatDuration, randomKey } from "@/lib/format";
import { useCanManage, useEndpoints } from "@/lib/queries";

type Detail = Schemas["DeliveryDetail"];
type Attempt = Schemas["Attempt"];

const explanations: Record<string, string> = {
  http_status: "The receiver answered with an error status.",
  timeout: "The receiver did not answer in time.",
  dns: "The host name could not be resolved.",
  connection: "The connection failed.",
  tls: "The TLS handshake failed. Check the receiver's certificate.",
  blocked_target: "The address is private or reserved, so EventForge refused to connect.",
  redirect_refused: "The receiver answered with a redirect. EventForge never follows redirects; register the final URL.",
  endpoint_inactive: "The endpoint was disabled or deleted before this attempt.",
  internal: "EventForge could not prepare the request.",
  lease_expired: "The worker stopped before it recorded an answer. The receiver may have processed the request.",
};

export default function DeliveryPage() {
  const { projectId, deliveryId } = useParams<{ projectId: string; deliveryId: string }>();
  const delivery = useQuery({
    queryKey: ["delivery", deliveryId],
    queryFn: () => unwrap(api.GET("/api/v1/projects/{projectId}/deliveries/{deliveryId}", { params: { path: { projectId, deliveryId } } })),
    refetchInterval: (q) => (q.state.data && !q.state.data.completed_at ? 1_500 : false),
  });
  return <QueryState query={delivery}>{(d) => <DeliveryDetails key={d.id} projectId={projectId} d={d} />}</QueryState>;
}

function DeliveryDetails({ projectId, d }: { projectId: string; d: Detail }) {
  const [confirming, setConfirming] = useState(false);
  const canManage = useCanManage(projectId);
  const endpoints = useEndpoints(projectId);
  const endpoint = endpoints.data?.find((e) => e.id === d.endpoint_id);
  const deleted = endpoints.data !== undefined && !endpoint;
  const failed = d.status === "failed_terminal" || d.status === "dead_lettered";
  return (
    <>
      <PageHeader
        title={`Delivery to ${d.endpoint_name}`}
        actions={
          failed &&
          canManage &&
          endpoint?.status === "active" && (
            <Button variant="primary" onClick={() => setConfirming(true)}>
              Replay delivery
            </Button>
          )
        }
      >
        <code className="break-all">{d.id}</code>
      </PageHeader>
      <div className="grid gap-6">
        {failed && (
          <Alert tone="bad" title={d.status === "dead_lettered" ? "Dead-lettered" : "Failed"}>
            <p>{d.status === "dead_lettered" ? "Every attempt failed, so EventForge stopped trying." : "The last attempt failed in a way that a retry would not fix."}</p>
            {canManage && endpoint?.status === "disabled" && <p>Enable the endpoint to replay this delivery.</p>}
            {canManage && deleted && <p>The endpoint was deleted, so this delivery cannot be replayed.</p>}
          </Alert>
        )}
        <Panel title="Details">
          <Facts
            items={[
              [
                "Status",
                <span key="status" aria-live="polite">
                  <Status value={d.status} />
                </span>,
              ],
              [
                "Event",
                <Link key="event" href={`/p/${projectId}/events/${d.event_id}`} className={textLink}>
                  {d.event_type}
                </Link>,
              ],
              [
                "Endpoint",
                endpoint ? (
                  <Link key="endpoint" href={`/p/${projectId}/endpoints/${d.endpoint_id}`} className={textLink}>
                    {d.endpoint_name}
                  </Link>
                ) : (
                  d.endpoint_name + (deleted ? " (deleted)" : "")
                ),
              ],
              ["Attempts", `${d.attempt_count} of ${d.max_attempts}`],
              ["Created", <Time key="created" value={d.created_at} />],
              d.next_attempt_at ? ["Next attempt", <Time key="next" value={d.next_attempt_at} />] : ["Finished", <Time key="finished" value={d.completed_at} />],
            ]}
          />
        </Panel>
        {(d.replay_of_delivery_id || d.replay_delivery_ids.length > 0) && (
          <Panel title="Replays">
            <ul className="grid gap-2">
              {d.replay_of_delivery_id && (
                <li>
                  This is a replay of{" "}
                  <Link href={`/p/${projectId}/deliveries/${d.replay_of_delivery_id}`} className={textLink}>
                    <Id value={d.replay_of_delivery_id} />
                  </Link>
                </li>
              )}
              {d.replay_delivery_ids.map((id) => (
                <li key={id}>
                  Replayed as{" "}
                  <Link href={`/p/${projectId}/deliveries/${id}`} className={textLink}>
                    <Id value={id} />
                  </Link>
                </li>
              ))}
            </ul>
          </Panel>
        )}
        <section aria-labelledby="attempts" className="grid gap-3">
          <h2 id="attempts" className="text-base font-semibold">
            Attempts
          </h2>
          {d.attempts.length === 0 ? (
            <EmptyState title={d.completed_at ? "No attempt was made" : "Waiting for the first attempt"} />
          ) : (
            <ol aria-label="Attempt timeline">
              {d.attempts.map((a, i) => (
                <AttemptItem key={a.number} a={a} last={i === d.attempts.length - 1} />
              ))}
            </ol>
          )}
        </section>
      </div>
      {confirming && <ReplayDialog projectId={projectId} d={d} onClose={() => setConfirming(false)} />}
    </>
  );
}

const outcomes = {
  started: [LoaderCircle, "text-accent", "In progress"],
  succeeded: [CheckCircle2, "text-good", "Succeeded"],
  failed: [CircleX, "text-bad", "Failed"],
  unknown: [CircleHelp, "text-warn", "Outcome unknown"],
} as const;

function AttemptItem({ a, last }: { a: Attempt; last: boolean }) {
  const [Icon, color, label] = outcomes[a.status];
  return (
    <li className="grid grid-cols-[1.5rem_minmax(0,1fr)] gap-x-3">
      <div className="grid grid-rows-[auto_1fr] justify-items-center">
        <Icon aria-hidden className={`size-6 ${color}`} />
        {!last && <span aria-hidden className="w-px bg-control" />}
      </div>
      <div className="min-w-0 pb-7">
        <h3 className="font-semibold">
          Attempt {a.number}: {label}
          {a.http_status !== null && <span className="font-normal text-ink-2">, HTTP {a.http_status}</span>}
        </h3>
        <dl className="mt-1 flex flex-wrap gap-x-5 gap-y-1 text-sm">
          <Inline label="Started" value={<Time value={a.started_at} />} />
          {a.duration_ms !== null && <Inline label="Took" value={formatDuration(a.duration_ms)} />}
          {a.response_bytes !== null && <Inline label="Response" value={`${formatBytes(a.response_bytes)}${a.response_content_type ? ` of ${a.response_content_type}` : ""}`} />}
          {a.retry_after_ms !== null && <Inline label="Receiver asked to wait" value={formatDuration(a.retry_after_ms)} />}
        </dl>
        {a.error_class && (
          <div className="mt-2">
            <p>{explanations[a.error_class] ?? "The attempt failed."}</p>
            {a.error_message && a.error_class !== "http_status" && <p className="text-sm break-words text-ink-2">{a.error_message}</p>}
          </div>
        )}
      </div>
    </li>
  );
}

function Inline({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="flex gap-1.5">
      <dt className="text-ink-2">{label}</dt>
      <dd className="min-w-0 break-words">{value}</dd>
    </div>
  );
}

function ReplayDialog({ projectId, d, onClose }: { projectId: string; d: Detail; onClose: () => void }) {
  const [key] = useState(randomKey); // one key per dialog, so a repeated click cannot send twice
  const router = useRouter();
  const client = useQueryClient();
  const replay = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/api/v1/projects/{projectId}/deliveries/{deliveryId}/replay", {
          params: { path: { projectId, deliveryId: d.id }, header: { "Idempotency-Key": key } },
        }),
      ),
    onSuccess: async (r) => {
      await client.invalidateQueries({ queryKey: ["delivery", d.id] });
      router.push(`/p/${projectId}/deliveries/${r.delivery_id}`);
    },
  });
  return (
    <Dialog title="Replay this delivery?" onClose={onClose}>
      <div className="grid gap-4">
        <FormError error={replay.error} />
        <p>
          EventForge sends the event to <strong className="break-words">{d.endpoint_name}</strong> again, as a new delivery. This record stays as it is, and the replay is written to the audit log.
        </p>
        <p className="text-ink-2">If the receiver already processed an earlier attempt, it receives the event twice.</p>
      </div>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <Button variant="primary" busy={replay.isPending || replay.isSuccess} onClick={() => replay.mutate()}>
          Replay delivery
        </Button>
      </DialogActions>
    </Dialog>
  );
}
