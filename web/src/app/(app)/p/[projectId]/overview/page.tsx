"use client";

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useParams } from "next/navigation";
import { HourlyColumns } from "@/components/charts";
import { SendExample } from "@/components/send-example";
import { ButtonLink, PageHeader, Panel, QueryState, Status, textLink, Time } from "@/components/ui";
import { api, unwrap, type DeliveryStatus, type Schemas } from "@/lib/api";
import { formatCount, formatDuration, formatInteger } from "@/lib/format";
import { useCanManage, useEndpoints, useProject } from "@/lib/queries";

type Metrics = Schemas["Metrics"];

const order: DeliveryStatus[] = ["succeeded", "queued", "processing", "retry_scheduled", "failed_terminal", "dead_lettered"];

export default function OverviewPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const project = useProject(projectId);
  const metrics = useQuery({
    queryKey: ["metrics", projectId],
    queryFn: () => unwrap(api.GET("/api/v1/projects/{projectId}/metrics", { params: { path: { projectId } } })),
    refetchInterval: 10_000,
  });
  return (
    <>
      <PageHeader title={project.data ? `${project.data.name} overview` : "Overview"}>
        Last 24 hours
        {metrics.data && (
          <>
            , as of <Time value={metrics.data.generated_at} />
          </>
        )}
      </PageHeader>
      <QueryState query={metrics} rows={5}>
        {(m) => (isQuiet(m) ? <Start projectId={projectId} /> : <Figures m={m} projectId={projectId} />)}
      </QueryState>
    </>
  );
}

const backlog = (m: Metrics) => m.backlog.queued + m.backlog.processing + m.backlog.retry_scheduled;

const isQuiet = (m: Metrics) => m.events_accepted === 0 && backlog(m) === 0 && order.every((s) => m.deliveries_by_status[s] === 0);

/** Never rounds an imperfect rate up to 100%. */
function share(n: number, of: number) {
  if (of === 0) return "–";
  return n === of ? "100%" : `${Math.min((100 * n) / of, 99.9).toFixed(1)}%`;
}

function Figures({ m, projectId }: { m: Metrics; projectId: string }) {
  const s = m.deliveries_by_status;
  const finished = s.succeeded + s.failed_terminal + s.dead_lettered;
  return (
    <div className="grid gap-6">
      <dl className="grid grid-cols-2 gap-px overflow-hidden rounded-xl border border-line bg-line lg:grid-cols-4">
        <Tile label="Events accepted" value={formatCount(m.events_accepted)} note="Stored durably" />
        <Tile label="Delivered" value={share(s.succeeded, finished)} note={finished ? `${formatInteger(s.succeeded)} of ${formatInteger(finished)} finished deliveries` : "No delivery finished yet"} />
        <Tile
          label="Backlog now"
          value={formatCount(backlog(m))}
          note={`${formatInteger(m.backlog.queued)} queued, ${formatInteger(m.backlog.processing)} processing, ${formatInteger(m.backlog.retry_scheduled)} waiting to retry`}
        />
        <Tile
          label="Receiver response, p95"
          value={formatDuration(m.attempt_latency.p95_ms)}
          note={m.attempt_latency.count ? `Median ${formatDuration(m.attempt_latency.p50_ms)} over ${formatInteger(m.attempt_latency.count)} answered attempts` : "No attempt was answered yet"}
        />
      </dl>
      <div className="grid gap-6 xl:grid-cols-2">
        <Panel>
          <HourlyColumns title="Events accepted per hour" rows={m.hourly} series={[{ key: "events", label: "Events", color: "var(--chart-1)" }]} />
        </Panel>
        <Panel>
          <HourlyColumns
            title="Deliveries finished per hour"
            rows={m.hourly}
            series={[
              { key: "succeeded", label: "Succeeded", color: "var(--chart-1)" },
              { key: "failed", label: "Failed or dead-lettered", color: "var(--chart-fail)" },
            ]}
          />
        </Panel>
        <Panel title="Deliveries by status">
          <ul className="-mx-2 grid gap-1">
            {order.map((k) => (
              <li key={k}>
                <Link href={`/p/${projectId}/deliveries?status=${k}`} className="flex min-h-10 items-center justify-between gap-4 rounded-lg px-2 hover:bg-sunken">
                  <Status value={k} />
                  <span className="tabular-nums">{formatInteger(s[k])}</span>
                </Link>
              </li>
            ))}
          </ul>
        </Panel>
        <Panel title="From acceptance to delivery">
          {m.delivery_latency.count ? (
            <>
              <dl className="grid grid-cols-3 gap-4">
                <Figure label="Median" ms={m.delivery_latency.p50_ms} />
                <Figure label="p95" ms={m.delivery_latency.p95_ms} />
                <Figure label="Average" ms={m.delivery_latency.avg_ms} />
              </dl>
              <p className="mt-4 text-sm text-ink-2">
                Time from storing an event to a successful answer, retries included, over {formatInteger(m.delivery_latency.count)} deliveries. Replays are left out.
                {m.delivery_latency.count < 20 && " With so few deliveries, p95 is close to the slowest one."}
              </p>
            </>
          ) : (
            <p className="text-ink-2">No delivery succeeded in this period.</p>
          )}
        </Panel>
      </div>
    </div>
  );
}

function Tile({ label, value, note }: { label: string; value: string; note: string }) {
  return (
    <div className="bg-surface p-4 sm:p-5">
      <dt className="text-sm text-ink-2">{label}</dt>
      <dd className="mt-1 text-2xl font-semibold tracking-tight sm:text-3xl">{value}</dd>
      <dd className="mt-1 text-sm text-ink-2">{note}</dd>
    </div>
  );
}

function Figure({ label, ms }: { label: string; ms: number | null }) {
  return (
    <div>
      <dt className="text-sm text-ink-2">{label}</dt>
      <dd className="text-xl font-semibold">{formatDuration(ms)}</dd>
    </div>
  );
}

/** Guides a project without recent events to its first delivery. */
function Start({ projectId }: { projectId: string }) {
  const endpoints = useEndpoints(projectId).data?.length ?? 0;
  const canManage = useCanManage(projectId);
  return (
    <Panel title="No events in the last 24 hours">
      <p className="mb-5 text-ink-2">
        Older ones are listed under{" "}
        <Link href={`/p/${projectId}/events`} className={textLink}>
          Events
        </Link>
        . To send an event:
      </p>
      <ol className="grid list-decimal gap-6 pl-5 marker:font-semibold">
        <li>
          <p className="mb-2">{endpoints ? `${endpoints} endpoint${endpoints > 1 ? "s are" : " is"} registered to receive events.` : "Register the URL that should receive your events."}</p>
          <ButtonLink href={`/p/${projectId}/endpoints`}>{endpoints || !canManage ? "View endpoints" : "Add an endpoint"}</ButtonLink>
        </li>
        <li>
          <p className="mb-2">Use an API key with the “Write events” permission.</p>
          <ButtonLink href={`/p/${projectId}/api-keys`}>Open API keys</ButtonLink>
        </li>
        <li>
          <p className="mb-2">Send an event with that key:</p>
          <SendExample projectId={projectId} />
        </li>
      </ol>
    </Panel>
  );
}
