"use client";

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import Link from "next/link";
import { useParams } from "next/navigation";
import { useState } from "react";
import { Button, Cell, Dialog, EmptyState, PageHeader, QueryState, SecretDialog, Table, textLink, Time } from "@/components/ui";
import { api, unwrap } from "@/lib/api";
import { useCanManage, useEndpoints } from "@/lib/queries";
import { EndpointForm, type EndpointValues } from "./form";

export default function EndpointsPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const endpoints = useEndpoints(projectId);
  const canManage = useCanManage(projectId);
  const client = useQueryClient();
  const [adding, setAdding] = useState(false);
  const [secret, setSecret] = useState<string | null>(null);
  const create = useMutation({
    mutationFn: (v: EndpointValues) => unwrap(api.POST("/api/v1/projects/{projectId}/endpoints", { params: { path: { projectId } }, body: v })),
    gcTime: 0, // the secret must not outlive its dialog
    onSuccess: (r) => {
      setAdding(false);
      setSecret(r.signing_secret);
      create.reset();
      return client.invalidateQueries({ queryKey: ["endpoints", projectId] });
    },
  });
  const add = (
    <Button
      variant="primary"
      onClick={() => {
        create.reset();
        setAdding(true);
      }}
    >
      <Plus aria-hidden className="size-4" /> Add endpoint
    </Button>
  );
  return (
    <>
      <PageHeader title="Endpoints" actions={canManage && !!endpoints.data?.length && add}>
        Every event of this project is sent to each active endpoint.
      </PageHeader>
      <QueryState
        query={endpoints}
        empty={{
          when: (d) => d.length === 0,
          show: (
            <EmptyState title="No endpoints" action={canManage && add}>
              <p>Without an endpoint, events are accepted and stored but not sent. An endpoint receives only the events accepted after it was added.</p>
            </EmptyState>
          ),
        }}
      >
        {(rows) => (
          <Table caption="Endpoints" head={[{ label: "Name" }, { label: "URL", hide: "sm" }, { label: "Status" }, { label: "Created (UTC)", hide: "lg" }]}>
            {rows.map((e) => (
              <tr key={e.id}>
                <Cell className="break-words">
                  <Link href={`/p/${projectId}/endpoints/${e.id}`} className={textLink}>
                    {e.name}
                  </Link>
                </Cell>
                <Cell hide="sm" className="break-all">
                  <code>{e.url}</code>
                </Cell>
                <Cell>{e.status === "active" ? "Active" : "Disabled"}</Cell>
                <Cell hide="lg">
                  <Time value={e.created_at} zone={false} />
                </Cell>
              </tr>
            ))}
          </Table>
        )}
      </QueryState>
      {adding && (
        <Dialog title="Add endpoint" onClose={() => setAdding(false)}>
          <EndpointForm
            initial={{ name: "", url: "", max_attempts: null }}
            error={create.error}
            busy={create.isPending}
            submit="Add endpoint"
            onSubmit={(v) => create.mutate(v)}
            onCancel={() => setAdding(false)}
          />
        </Dialog>
      )}
      {secret && (
        <SecretDialog title="Endpoint added" name="signing secret" secret={secret} onClose={() => setSecret(null)}>
          <p className="text-sm text-ink-2">The receiver uses it to check the X-EventForge-Signature header of each request.</p>
        </SecretDialog>
      )}
    </>
  );
}
