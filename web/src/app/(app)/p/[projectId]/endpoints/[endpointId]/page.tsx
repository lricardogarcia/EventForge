"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams, useRouter } from "next/navigation";
import { useState } from "react";
import { Alert, Button, ButtonLink, Dialog, DialogActions, Facts, FormError, Id, PageHeader, Panel, QueryState, SecretDialog, Time } from "@/components/ui";
import { api, unwrap, type Endpoint } from "@/lib/api";
import { useCanManage } from "@/lib/queries";
import { EndpointForm, type EndpointValues } from "../form";

export default function EndpointPage() {
  const { projectId, endpointId } = useParams<{ projectId: string; endpointId: string }>();
  const endpoint = useQuery({
    queryKey: ["endpoint", endpointId],
    queryFn: () => unwrap(api.GET("/api/v1/projects/{projectId}/endpoints/{endpointId}", { params: { path: { projectId, endpointId } } })),
  });
  return (
    <QueryState query={endpoint}>
      {(e) => {
        const ends = e.previous_secret_expires_at;
        // Compared with the time of the read, so that rendering stays pure.
        const overlap = ends && new Date(ends).getTime() > endpoint.dataUpdatedAt ? ends : null;
        return <EndpointDetails endpoint={e} overlap={overlap} />;
      }}
    </QueryState>
  );
}

type DialogName = "edit" | "rotate" | "delete" | "disable";

function EndpointDetails({ endpoint: e, overlap }: { endpoint: Endpoint; overlap: string | null }) {
  const params = { path: { projectId: e.project_id, endpointId: e.id } };
  const router = useRouter();
  const client = useQueryClient();
  const canManage = useCanManage(e.project_id);
  const [dialog, setDialog] = useState<DialogName | null>(null);
  const [secret, setSecret] = useState<string | null>(null);

  const refresh = (next?: Endpoint) => {
    if (next) client.setQueryData(["endpoint", e.id], next);
    return client.invalidateQueries({ queryKey: ["endpoints", e.project_id] });
  };
  const update = useMutation({
    mutationFn: (body: Partial<EndpointValues> & { status?: Endpoint["status"] }) =>
      unwrap(api.PATCH("/api/v1/projects/{projectId}/endpoints/{endpointId}", { params, body })),
    onSuccess: (next) => {
      setDialog(null);
      return refresh(next);
    },
  });
  const rotate = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/projects/{projectId}/endpoints/{endpointId}/rotate-secret", { params })),
    gcTime: 0,
    onSuccess: (r) => {
      setDialog(null);
      setSecret(r.signing_secret);
      rotate.reset();
      return refresh(r.endpoint);
    },
  });
  const remove = useMutation({
    mutationFn: () => unwrap(api.DELETE("/api/v1/projects/{projectId}/endpoints/{endpointId}", { params })),
    onSuccess: async () => {
      await refresh();
      router.push(`/p/${e.project_id}/endpoints`);
    },
  });
  const open = (d: DialogName) => {
    update.reset();
    rotate.reset();
    remove.reset();
    setDialog(d);
  };
  const close = () => setDialog(null);

  return (
    <>
      <PageHeader
        title={e.name}
        actions={
          canManage && (
            <>
              <Button onClick={() => open("edit")}>Edit</Button>
              {e.status === "active" ? (
                <Button onClick={() => open("disable")}>Disable</Button>
              ) : (
                <Button variant="primary" busy={update.isPending} onClick={() => update.mutate({ status: "active" })}>
                  Enable
                </Button>
              )}
            </>
          )
        }
      >
        <code className="break-all">{e.url}</code>
      </PageHeader>
      <div className="grid gap-6">
        {e.status === "disabled" && <Alert tone="warn">This endpoint is disabled. New events are not sent to it.</Alert>}
        {dialog === null && <FormError error={update.error} />}
        <Panel title="Details" actions={<ButtonLink href={`/p/${e.project_id}/deliveries?endpoint=${e.id}`}>View deliveries</ButtonLink>}>
          <Facts
            items={[
              ["Status", e.status === "active" ? "Active" : "Disabled"],
              ["Maximum attempts", e.max_attempts ?? "Server default"],
              ["ID", <Id key="id" value={e.id} />],
              ["Created", <Time key="created" value={e.created_at} />],
              ["Last changed", <Time key="updated" value={e.updated_at} />],
            ]}
          />
        </Panel>
        <Panel title="Signing secret" actions={canManage && <Button onClick={() => open("rotate")}>Rotate secret</Button>}>
          <p className="max-w-prose text-ink-2">
            Version {e.secret_version}. Each request carries an HMAC-SHA256 signature made with this secret, which cannot be displayed again.
            {overlap && (
              <>
                {" "}
                Requests are also signed with the previous secret until <Time value={overlap} />.
              </>
            )}
          </p>
        </Panel>
        {canManage && (
          <Panel title="Delete endpoint">
            <p className="mb-4 max-w-prose text-ink-2">Pending deliveries fail, and the delivery history is kept. A deleted endpoint cannot be restored.</p>
            <Button variant="danger" onClick={() => open("delete")}>
              Delete endpoint
            </Button>
          </Panel>
        )}
      </div>

      {dialog === "edit" && (
        <Dialog title="Edit endpoint" onClose={close}>
          <EndpointForm initial={e} error={update.error} busy={update.isPending} submit="Save changes" onSubmit={(v) => update.mutate(v)} onCancel={close} />
        </Dialog>
      )}
      {dialog === "disable" && (
        <Dialog title="Disable endpoint?" onClose={close}>
          <div className="grid gap-4">
            <FormError error={update.error} />
            <p>New events are not sent to this endpoint. Pending deliveries fail at their next attempt, and you can replay them after enabling it again.</p>
          </div>
          <DialogActions>
            <Button onClick={close}>Cancel</Button>
            <Button variant="danger" busy={update.isPending} onClick={() => update.mutate({ status: "disabled" })}>
              Disable endpoint
            </Button>
          </DialogActions>
        </Dialog>
      )}
      {dialog === "rotate" && (
        <Dialog title="Rotate signing secret?" onClose={close}>
          <div className="grid gap-4">
            <FormError error={rotate.error} />
            <ol className="grid list-decimal gap-2 pl-5">
              <li>You receive a new secret, shown once.</li>
              <li>For a limited time, requests are signed with both secrets, so the receiver keeps working.</li>
              <li>Put the new secret in the receiver before that time ends.</li>
            </ol>
            {overlap && <Alert tone="warn">A rotation is already in progress. Rotating again retires the oldest secret immediately.</Alert>}
          </div>
          <DialogActions>
            <Button onClick={close}>Cancel</Button>
            <Button variant="primary" busy={rotate.isPending} onClick={() => rotate.mutate()}>
              Rotate secret
            </Button>
          </DialogActions>
        </Dialog>
      )}
      {dialog === "delete" && (
        <Dialog title="Delete endpoint?" onClose={close}>
          <div className="grid gap-4">
            <FormError error={remove.error} />
            <p>
              <strong className="break-words">{e.name}</strong> stops receiving events immediately. This cannot be undone.
            </p>
          </div>
          <DialogActions>
            <Button onClick={close}>Cancel</Button>
            <Button variant="danger" busy={remove.isPending || remove.isSuccess} onClick={() => remove.mutate()}>
              Delete endpoint
            </Button>
          </DialogActions>
        </Dialog>
      )}
      {secret && <SecretDialog title="Secret rotated" name="signing secret" secret={secret} onClose={() => setSecret(null)} />}
    </>
  );
}
