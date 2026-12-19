"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useParams } from "next/navigation";
import { useState } from "react";
import { Alert, Button, Cell, Dialog, DialogActions, EmptyState, Field, fieldError, FormError, Input, PageHeader, QueryState, SecretDialog, Select, Table, Time } from "@/components/ui";
import { api, unwrap, type Schemas } from "@/lib/api";
import { useCanManage } from "@/lib/queries";

type ApiKey = Schemas["ApiKey"];
type Scope = ApiKey["scopes"][number];
const scopeLabels: Record<Scope, string> = { "events:write": "Write events", "events:read": "Read events and deliveries" };

export default function ApiKeysPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const canManage = useCanManage(projectId);
  const [creating, setCreating] = useState(false);
  const [token, setToken] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<ApiKey | null>(null);
  const keys = useQuery({
    queryKey: ["api-keys", projectId],
    queryFn: async () => (await unwrap(api.GET("/api/v1/projects/{projectId}/api-keys", { params: { path: { projectId } } }))).data,
  });
  const create = (
    <Button variant="primary" onClick={() => setCreating(true)}>
      <Plus aria-hidden className="size-4" /> Create API key
    </Button>
  );
  return (
    <>
      <PageHeader title="API keys" actions={canManage && !!keys.data?.length && create}>
        Applications use them to send or read this project&apos;s events.
      </PageHeader>
      <QueryState
        query={keys}
        empty={{
          when: (d) => d.length === 0,
          show: (
            <EmptyState title="No API keys" action={canManage && create}>
              <p>Create one key per application, so that you can revoke it without affecting the others.</p>
            </EmptyState>
          ),
        }}
      >
        {(rows) => (
          <Table
            caption="API keys"
            head={[{ label: "Name" }, { label: "Permissions", hide: "md" }, { label: "Last used (UTC)", hide: "lg" }, { label: "Status" }, ...(canManage ? [{ label: "Actions" }] : [])]}
          >
            {rows.map((k) => {
              const state = k.revoked_at ? "Revoked" : k.expires_at && new Date(k.expires_at).getTime() <= keys.dataUpdatedAt ? "Expired" : "Active";
              return (
                <tr key={k.id}>
                  <Cell className="break-words">
                    <span className="font-medium">{k.name}</span>
                    <code className="block break-all text-ink-2">{k.prefix}…</code>
                  </Cell>
                  <Cell hide="md">{k.scopes.map((s) => scopeLabels[s]).join(", ")}</Cell>
                  <Cell hide="lg">{k.last_used_at ? <Time value={k.last_used_at} zone={false} /> : "Never"}</Cell>
                  <Cell>
                    {state}
                    {state === "Active" && k.expires_at && (
                      <span className="block text-sm text-ink-2">
                        until <Time value={k.expires_at} />
                      </span>
                    )}
                  </Cell>
                  {canManage && (
                    <Cell>
                      {state === "Active" ? (
                        <Button variant="quiet" className="-my-2 -ml-2" aria-label={`Revoke ${k.name}`} onClick={() => setRevoking(k)}>
                          Revoke
                        </Button>
                      ) : (
                        "–"
                      )}
                    </Cell>
                  )}
                </tr>
              );
            })}
          </Table>
        )}
      </QueryState>
      {creating && (
        <CreateKey
          projectId={projectId}
          onClose={() => setCreating(false)}
          onCreated={(t) => {
            setCreating(false);
            setToken(t);
          }}
        />
      )}
      {token && <SecretDialog title="API key created" name="API key" secret={token} onClose={() => setToken(null)} />}
      {revoking && <RevokeKey apiKey={revoking} onClose={() => setRevoking(null)} />}
    </>
  );
}

function CreateKey({ projectId, onClose, onCreated }: { projectId: string; onClose: () => void; onCreated: (token: string) => void }) {
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<Scope[]>(["events:write"]);
  const [days, setDays] = useState("90");
  const client = useQueryClient();
  const create = useMutation({
    gcTime: 0, // the token must not outlive its dialog
    mutationFn: () =>
      unwrap(
        api.POST("/api/v1/projects/{projectId}/api-keys", {
          params: { path: { projectId } },
          body: { name, scopes, expires_at: days ? new Date(Date.now() + Number(days) * 86_400_000).toISOString() : null },
        }),
      ),
    onSuccess: (r) => {
      void client.invalidateQueries({ queryKey: ["api-keys", projectId] });
      onCreated(r.token);
    },
  });
  return (
    <Dialog title="Create API key" onClose={onClose}>
      <form
        className="grid gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <FormError error={create.error} fields={["name"]} />
        <Field label="Name" hint="The application that will use it." error={fieldError(create.error, "name")}>
          <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <fieldset>
          <legend className="mb-1.5 text-sm font-semibold">Permissions</legend>
          {(Object.keys(scopeLabels) as Scope[]).map((s) => (
            <label key={s} className="flex min-h-8 items-center gap-2.5">
              <input
                type="checkbox"
                className="size-4.5 accent-ink"
                checked={scopes.includes(s)}
                onChange={(e) => setScopes(e.target.checked ? [...scopes, s] : scopes.filter((x) => x !== s))}
              />
              {scopeLabels[s]}
            </label>
          ))}
        </fieldset>
        <Field label="Expires">
          <Select value={days} onChange={(e) => setDays(e.target.value)}>
            <option value="30">In 30 days</option>
            <option value="90">In 90 days</option>
            <option value="365">In 1 year</option>
            <option value="">Never</option>
          </Select>
        </Field>
        {!days && <Alert tone="warn">A key that never expires stays valid until someone revokes it.</Alert>}
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={create.isPending} disabled={scopes.length === 0}>
            Create API key
          </Button>
        </DialogActions>
      </form>
    </Dialog>
  );
}

function RevokeKey({ apiKey, onClose }: { apiKey: ApiKey; onClose: () => void }) {
  const client = useQueryClient();
  const revoke = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/projects/{projectId}/api-keys/{keyId}/revoke", { params: { path: { projectId: apiKey.project_id, keyId: apiKey.id } } })),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ["api-keys", apiKey.project_id] });
      onClose();
    },
  });
  return (
    <Dialog title="Revoke API key?" onClose={onClose}>
      <div className="grid gap-4">
        <FormError error={revoke.error} />
        <p>
          Requests that use <strong className="break-words">{apiKey.name}</strong> are rejected immediately. This cannot be undone.
        </p>
      </div>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <Button variant="danger" busy={revoke.isPending} onClick={() => revoke.mutate()}>
          Revoke key
        </Button>
      </DialogActions>
    </Dialog>
  );
}
