"use client";

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useState } from "react";
import { Button, Cell, Dialog, DialogActions, EmptyState, Field, fieldError, FormError, Input, PageHeader, QueryState, Select, Table, textLink, Time } from "@/components/ui";
import { api, unwrap, type Schemas } from "@/lib/api";
import { useOrganizations, useProjects, useRole } from "@/lib/queries";

type Project = Schemas["Project"];

export default function ProjectsPage() {
  const { orgId } = useParams<{ orgId: string }>();
  const projects = useProjects(orgId);
  const role = useRole(orgId);
  const name = useOrganizations().data?.find((o) => o.id === orgId)?.name;
  const canManage = role === "owner" || role === "admin";
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Project | null>(null);
  const create = (
    <Button variant="primary" onClick={() => setCreating(true)}>
      <Plus aria-hidden className="size-4" /> New project
    </Button>
  );
  return (
    <>
      <PageHeader title="Projects" actions={canManage && !!projects.data?.length && create}>
        {name && <>Each project of {name} has its own events, endpoints and API keys.</>}
      </PageHeader>
      <QueryState
        query={projects}
        empty={{
          when: (d) => d.length === 0,
          show: (
            <EmptyState title="No projects yet" action={canManage && create}>
              <p>A project groups the events of one application with the endpoints that receive them.</p>
              {role === "viewer" && <p>Ask an admin of this organization to create one.</p>}
            </EmptyState>
          ),
        }}
      >
        {(rows) => (
          <Table
            caption="Projects"
            head={[{ label: "Name" }, { label: "Slug", hide: "md" }, { label: "Status", hide: "sm" }, { label: "Created (UTC)", hide: "lg" }, ...(canManage ? [{ label: "Actions" }] : [])]}
          >
            {rows.map((p) => (
              <tr key={p.id}>
                <Cell className="break-words">
                  <Link href={`/p/${p.id}/overview`} className={textLink}>
                    {p.name}
                  </Link>
                </Cell>
                <Cell hide="md">
                  <code>{p.slug}</code>
                </Cell>
                <Cell hide="sm">{p.status === "active" ? "Active" : "Archived"}</Cell>
                <Cell hide="lg">
                  <Time value={p.created_at} zone={false} />
                </Cell>
                {canManage && (
                  <Cell>
                    <Button variant="quiet" className="-my-2 -ml-2" aria-label={`Edit ${p.name}`} onClick={() => setEditing(p)}>
                      Edit
                    </Button>
                  </Cell>
                )}
              </tr>
            ))}
          </Table>
        )}
      </QueryState>
      {creating && <CreateProject orgId={orgId} onClose={() => setCreating(false)} />}
      {editing && <EditProject project={editing} onClose={() => setEditing(null)} />}
    </>
  );
}

function CreateProject({ orgId, onClose }: { orgId: string; onClose: () => void }) {
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const router = useRouter();
  const client = useQueryClient();
  const create = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/organizations/{orgId}/projects", { params: { path: { orgId } }, body: { name, ...(slug ? { slug } : {}) } })),
    onSuccess: async (p) => {
      await client.invalidateQueries({ queryKey: ["projects", orgId] });
      router.push(`/p/${p.id}/overview`);
    },
  });
  return (
    <Dialog title="New project" onClose={onClose}>
      <form
        className="grid gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <FormError error={create.error} fields={["name", "slug"]} />
        <Field label="Name" error={fieldError(create.error, "name")}>
          <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Slug (optional)" hint="Lowercase letters, digits and hyphens. Derived from the name when empty." error={fieldError(create.error, "slug")}>
          <Input maxLength={63} autoCapitalize="none" spellCheck={false} value={slug} onChange={(e) => setSlug(e.target.value)} />
        </Field>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={create.isPending || create.isSuccess}>
            Create project
          </Button>
        </DialogActions>
      </form>
    </Dialog>
  );
}

function EditProject({ project, onClose }: { project: Project; onClose: () => void }) {
  const [name, setName] = useState(project.name);
  const [status, setStatus] = useState(project.status);
  const client = useQueryClient();
  const save = useMutation({
    mutationFn: () => unwrap(api.PATCH("/api/v1/projects/{projectId}", { params: { path: { projectId: project.id } }, body: { name, status } })),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["projects", project.organization_id] }),
        client.invalidateQueries({ queryKey: ["project", project.id] }),
      ]);
      onClose();
    },
  });
  return (
    <Dialog title={`Edit ${project.name}`} onClose={onClose}>
      <form
        className="grid gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate();
        }}
      >
        <FormError error={save.error} fields={["name"]} />
        <Field label="Name" error={fieldError(save.error, "name")}>
          <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Status" hint="An archived project rejects new events and keeps its history.">
          <Select value={status} onChange={(e) => setStatus(e.target.value as Project["status"])}>
            <option value="active">Active</option>
            <option value="archived">Archived</option>
          </Select>
        </Field>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={save.isPending}>
            Save changes
          </Button>
        </DialogActions>
      </form>
    </Dialog>
  );
}
