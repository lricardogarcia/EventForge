"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams, useRouter } from "next/navigation";
import { useState } from "react";
import { Alert, Button, Cell, Dialog, DialogActions, Field, fieldError, FormError, Input, PageHeader, Panel, QueryState, Select, Table, Time } from "@/components/ui";
import { api, unwrap, type Role, type Schemas } from "@/lib/api";
import { useOrganizations, useSession } from "@/lib/queries";

const roles: Record<Role, string> = {
  owner: "Full control, including members and organization settings",
  admin: "Manages projects, endpoints and API keys; replays deliveries; reads the audit log",
  viewer: "Reads events, deliveries and settings",
};

export default function SettingsPage() {
  const { orgId } = useParams<{ orgId: string }>();
  const organizations = useOrganizations();
  const org = organizations.data?.find((o) => o.id === orgId);
  const isOwner = org?.role === "owner";
  const [creating, setCreating] = useState(false);
  return (
    <>
      <PageHeader title="Members and settings" actions={organizations.data?.some((o) => o.role === "owner") && <Button onClick={() => setCreating(true)}>New organization</Button>}>
        {org?.name}
      </PageHeader>
      <div className="grid gap-6">
        {org && isOwner && <Rename key={org.id} org={org} />}
        <Members orgId={orgId} isOwner={isOwner} />
        <Panel title="Roles">
          <dl className="grid gap-3">
            {Object.entries(roles).map(([role, text]) => (
              <div key={role} className="grid gap-x-4 sm:grid-cols-[6rem_1fr]">
                <dt className="font-medium">{role}</dt>
                <dd className="text-ink-2">{text}</dd>
              </div>
            ))}
          </dl>
        </Panel>
      </div>
      {creating && <CreateOrganization onClose={() => setCreating(false)} />}
    </>
  );
}

function Rename({ org }: { org: Schemas["Organization"] }) {
  const [name, setName] = useState(org.name);
  const client = useQueryClient();
  const save = useMutation({
    mutationFn: () => unwrap(api.PATCH("/api/v1/organizations/{orgId}", { params: { path: { orgId: org.id } }, body: { name } })),
    onSuccess: () => client.invalidateQueries({ queryKey: ["organizations"] }),
  });
  return (
    <Panel title="Organization">
      <form
        className="grid max-w-md gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate();
        }}
      >
        <FormError error={save.error} fields={["name"]} />
        {save.isSuccess && name === org.name && <Alert tone="good">Name saved.</Alert>}
        <Field label="Name" error={fieldError(save.error, "name")}>
          <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Button type="submit" className="justify-self-start" busy={save.isPending} disabled={name === org.name}>
          Save name
        </Button>
      </form>
    </Panel>
  );
}

function Members({ orgId, isOwner }: { orgId: string; isOwner: boolean }) {
  const me = useSession().data?.user.id;
  const client = useQueryClient();
  const [removing, setRemoving] = useState<Schemas["Member"] | null>(null);
  const members = useQuery({
    queryKey: ["members", orgId],
    queryFn: async () => (await unwrap(api.GET("/api/v1/organizations/{orgId}/members", { params: { path: { orgId } } }))).data,
  });
  const refresh = () => Promise.all([client.invalidateQueries({ queryKey: ["members", orgId] }), client.invalidateQueries({ queryKey: ["organizations"] })]);
  const change = useMutation({
    mutationFn: ({ userId, role }: { userId: string; role: Role }) =>
      unwrap(api.PATCH("/api/v1/organizations/{orgId}/members/{userId}", { params: { path: { orgId, userId } }, body: { role } })),
    onSettled: refresh,
  });
  const remove = useMutation({
    mutationFn: (userId: string) => unwrap(api.DELETE("/api/v1/organizations/{orgId}/members/{userId}", { params: { path: { orgId, userId } } })),
    onSuccess: async () => {
      setRemoving(null);
      await refresh();
    },
  });
  return (
    <section aria-labelledby="members" className="grid gap-3">
      <h2 id="members" className="text-base font-semibold">
        Members
      </h2>
      <FormError error={change.error} />
      <QueryState query={members} rows={2}>
        {(rows) => (
          <Table caption="Members" head={[{ label: "Email" }, { label: "Role" }, { label: "Added (UTC)", hide: "md" }, ...(isOwner ? [{ label: "Actions" }] : [])]}>
            {rows.map((m) => (
              <tr key={m.user_id}>
                <Cell className="max-lg:wrap-anywhere">
                  {m.email}
                  {m.user_id === me && <span className="text-ink-2"> (you)</span>}
                </Cell>
                <Cell>
                  {isOwner ? (
                    <Select
                      aria-label={`Role of ${m.email}`}
                      className="-my-1.5 w-26"
                      value={m.role}
                      disabled={change.isPending}
                      onChange={(e) => change.mutate({ userId: m.user_id, role: e.target.value as Role })}
                    >
                      {Object.keys(roles).map((r) => (
                        <option key={r}>{r}</option>
                      ))}
                    </Select>
                  ) : (
                    m.role
                  )}
                </Cell>
                <Cell hide="md">
                  <Time value={m.created_at} zone={false} />
                </Cell>
                {isOwner && (
                  <Cell>
                    <Button
                      variant="quiet"
                      className="-my-2 -ml-2"
                      aria-label={`Remove ${m.email}`}
                      onClick={() => {
                        remove.reset();
                        setRemoving(m);
                      }}
                    >
                      Remove
                    </Button>
                  </Cell>
                )}
              </tr>
            ))}
          </Table>
        )}
      </QueryState>
      {isOwner && (
        <div className="text-sm text-ink-2">
          <p>New accounts are created on the server, where the command asks for a first password:</p>
          <pre className="mt-2 rounded-lg bg-sunken p-3 break-words whitespace-pre-wrap text-ink">
            {`docker compose run --rm cli member add --organization-id ${orgId} --email person@example.com --role viewer`}
          </pre>
        </div>
      )}
      {removing && (
        <Dialog title="Remove member?" onClose={() => setRemoving(null)}>
          <div className="grid gap-4">
            <FormError error={remove.error} />
            <p>
              <strong className="break-all">{removing.email}</strong> loses access to this organization immediately. The audit log keeps their past actions.
            </p>
          </div>
          <DialogActions>
            <Button onClick={() => setRemoving(null)}>Cancel</Button>
            <Button variant="danger" busy={remove.isPending} onClick={() => remove.mutate(removing.user_id)}>
              Remove member
            </Button>
          </DialogActions>
        </Dialog>
      )}
    </section>
  );
}

function CreateOrganization({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState("");
  const router = useRouter();
  const client = useQueryClient();
  const create = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/organizations", { body: { name } })),
    onSuccess: async (o) => {
      await client.invalidateQueries({ queryKey: ["organizations"] });
      router.push(`/o/${o.id}/projects`);
    },
  });
  return (
    <Dialog title="New organization" onClose={onClose}>
      <form
        className="grid gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <FormError error={create.error} fields={["name"]} />
        <Field label="Name" hint="Data is never shared between organizations. You become the owner." error={fieldError(create.error, "name")}>
          <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={create.isPending || create.isSuccess}>
            Create organization
          </Button>
        </DialogActions>
      </form>
    </Dialog>
  );
}
