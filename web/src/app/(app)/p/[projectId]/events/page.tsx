"use client";

import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useParams } from "next/navigation";
import { Suspense, useState } from "react";
import { LoadMore, pages } from "@/components/pagination";
import { SendExample } from "@/components/send-example";
import { Button, Cell, EmptyState, Field, Id, Input, PageHeader, QueryState, Table, textLink, Time } from "@/components/ui";
import { api, unwrap } from "@/lib/api";
import { useFilters, utcInput } from "@/lib/use-filters";

type Filters = Record<"type" | "from" | "to", string>;
const none: Filters = { type: "", from: "", to: "" };

export default function EventsPage() {
  return (
    <Suspense>
      <Events />
    </Suspense>
  );
}

function Events() {
  const { projectId } = useParams<{ projectId: string }>();
  const { values, apply, active } = useFilters(["type", "from", "to"] as const);
  const { type, from, to } = values;
  const events = useInfiniteQuery({
    queryKey: ["events", projectId, type, from, to],
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/projects/{projectId}/events", {
          params: { path: { projectId }, query: { limit: 25, cursor: pageParam, type: type || undefined, from: utcInput(from), to: utcInput(to) } },
        }),
      ),
    getNextPageParam: (last) => last.next_cursor,
    select: pages,
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <PageHeader title="Events" actions={<Button onClick={() => events.refetch()}>Refresh</Button>}>
        Everything this project accepted, newest first.
      </PageHeader>
      <EventFilters key={`${type}|${from}|${to}`} values={values} apply={apply} active={active} />
      <QueryState
        query={events}
        rows={8}
        empty={{
          when: (d) => d.length === 0,
          show: active ? (
            <EmptyState title="No events match these filters" action={<Button onClick={() => apply(none)}>Clear filters</Button>} />
          ) : (
            <EmptyState title="No events yet">
              <p>Send the first one with an API key of this project:</p>
              <SendExample projectId={projectId} />
            </EmptyState>
          ),
        }}
      >
        {(rows) => (
          <Table
            caption="Events"
            head={[{ label: "Type" }, { label: "Event", hide: "sm" }, { label: "External ID", hide: "lg" }, { label: "Deliveries", hide: "md", numeric: true }, { label: "Received (UTC)" }]}
          >
            {rows.map((e) => (
              <tr key={e.id}>
                <Cell className="break-words">
                  <Link href={`/p/${projectId}/events/${e.id}`} className={textLink}>
                    {e.type}
                  </Link>
                </Cell>
                <Cell hide="sm">
                  <Id value={e.id} />
                </Cell>
                <Cell hide="lg" className="break-all">
                  {e.external_id ?? "–"}
                </Cell>
                <Cell hide="md" numeric>
                  {e.delivery_count}
                </Cell>
                <Cell>
                  <Time value={e.received_at} zone={false} />
                </Cell>
              </tr>
            ))}
          </Table>
        )}
      </QueryState>
      <LoadMore query={events} />
    </>
  );
}

function EventFilters({ values, apply, active }: { values: Filters; apply: (f: Filters) => void; active: boolean }) {
  const [draft, setDraft] = useState(values);
  return (
    <form
      role="search"
      className="mb-5 flex flex-wrap items-end gap-3 *:min-w-44 *:max-sm:w-full"
      onSubmit={(e) => {
        e.preventDefault();
        apply(draft);
      }}
    >
      <Field label="Received from (UTC)">
        <Input type="datetime-local" value={draft.from} onChange={(e) => setDraft({ ...draft, from: e.target.value })} />
      </Field>
      <Field label="Received before (UTC)">
        <Input type="datetime-local" value={draft.to} onChange={(e) => setDraft({ ...draft, to: e.target.value })} />
      </Field>
      <Field label="Event type">
        <Input placeholder="order.created" maxLength={128} autoCapitalize="none" spellCheck={false} value={draft.type} onChange={(e) => setDraft({ ...draft, type: e.target.value })} />
      </Field>
      <div className="flex gap-2">
        <Button type="submit">Apply filters</Button>
        {active && (
          <Button variant="quiet" onClick={() => apply(none)}>
            Clear
          </Button>
        )}
      </div>
    </form>
  );
}
