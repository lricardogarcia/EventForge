"use client";

import { useMutation } from "@tanstack/react-query";
import { Activity, FolderKanban, KeyRound, LogOut, Menu, ScrollText, Send, Settings, Webhook, Zap, type LucideIcon } from "lucide-react";
import Link from "next/link";
import { useParams, usePathname, useRouter } from "next/navigation";
import { useId, useState, type ReactNode } from "react";
import { api, unwrap } from "@/lib/api";
import { loadPage } from "@/lib/navigate";
import { useOrganizations, useProject, useProjects, useRole, useSession } from "@/lib/queries";
import { Alert, Button, cx } from "./ui";
import { Wordmark } from "./wordmark";

const projectLinks: [slug: string, label: string, icon: LucideIcon][] = [
  ["overview", "Overview", Activity],
  ["events", "Events", Zap],
  ["deliveries", "Deliveries", Send],
  ["endpoints", "Endpoints", Webhook],
  ["api-keys", "API keys", KeyRound],
];

export function Shell({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="min-h-dvh lg:grid lg:grid-cols-[16rem_minmax(0,1fr)]">
      <a href="#main" className="sr-only z-50 rounded-lg bg-ink px-4 py-2 text-surface focus:not-sr-only focus:fixed focus:top-3 focus:left-3">
        Skip to content
      </a>
      <div className="border-b border-line bg-surface lg:sticky lg:top-0 lg:h-dvh lg:overflow-y-auto lg:border-r lg:border-b-0">
        <div className="flex items-center justify-between px-4 py-3 lg:px-5 lg:pt-5">
          <Wordmark />
          <Button variant="quiet" className="lg:hidden" aria-expanded={open} aria-controls="navigation" onClick={() => setOpen(!open)}>
            <Menu aria-hidden className="size-5" /> Menu
          </Button>
        </div>
        <div id="navigation" className={cx("px-3 pb-4 lg:block", !open && "hidden")}>
          <Navigation onNavigate={() => setOpen(false)} />
        </div>
      </div>
      <main id="main" tabIndex={-1} className="mx-auto w-full max-w-6xl min-w-0 px-4 py-6 outline-none sm:px-6 lg:px-10 lg:py-9">
        {children}
      </main>
    </div>
  );
}

const selectStyle = "min-h-10 w-full min-w-0 rounded-lg border border-control bg-surface px-2.5 text-sm font-medium disabled:opacity-60";

function Navigation({ onNavigate }: { onNavigate: () => void }) {
  const path = usePathname();
  const params = useParams<{ orgId?: string; projectId?: string }>();
  const router = useRouter();
  const project = useProject(params.projectId);
  const organizations = useOrganizations();
  const orgId = params.orgId ?? project.data?.organization_id;
  const projects = useProjects(orgId);
  const role = useRole(orgId);
  const session = useSession();
  const ids = useId();
  const logout = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/auth/logout")),
    onSuccess: () => loadPage("/login"),
  });
  const go = (href: string) => {
    router.push(href);
    onNavigate();
  };
  const item = (href: string, label: string, Icon: LucideIcon) => {
    const active = path === href || path.startsWith(`${href}/`);
    return (
      <li key={href}>
        <Link
          href={href}
          onClick={onNavigate}
          aria-current={active ? "page" : undefined}
          className={cx("flex min-h-10 items-center gap-3 rounded-lg px-3 text-sm font-medium", active ? "bg-ink text-surface" : "text-ink-2 hover:bg-sunken hover:text-ink")}
        >
          <Icon aria-hidden className="size-4.5" />
          {label}
        </Link>
      </li>
    );
  };

  return (
    <div className="grid gap-5">
      <div className="grid gap-3 px-1 pt-2">
        <div className="grid gap-1">
          <label htmlFor={`${ids}-org`} className="text-sm text-ink-2">
            Organization
          </label>
          <select id={`${ids}-org`} className={selectStyle} value={orgId ?? ""} onChange={(e) => go(`/o/${e.target.value}/projects`)}>
            {!orgId && <option value="">Choose an organization</option>}
            {organizations.data?.map((o) => (
              <option key={o.id} value={o.id}>
                {o.name}
              </option>
            ))}
          </select>
        </div>
        <div className="grid gap-1">
          <label htmlFor={`${ids}-project`} className="text-sm text-ink-2">
            Project
          </label>
          <select
            id={`${ids}-project`}
            className={selectStyle}
            value={params.projectId ?? ""}
            disabled={!projects.data?.length}
            onChange={(e) => {
              // Stay in the same section when switching between projects.
              const section = params.projectId ? path.split("/")[3] : undefined;
              go(`/p/${e.target.value}/${section ?? "overview"}`);
            }}
          >
            {!params.projectId && <option value="">{projects.data?.length === 0 ? "No projects yet" : "Choose a project"}</option>}
            {projects.data?.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
                {p.status === "archived" ? " (archived)" : ""}
              </option>
            ))}
          </select>
        </div>
      </div>

      {params.projectId && (
        <nav aria-label="Project">
          <ul className="grid gap-0.5">{projectLinks.map(([slug, label, Icon]) => item(`/p/${params.projectId}/${slug}`, label, Icon))}</ul>
        </nav>
      )}

      {orgId && (
        <nav aria-label="Organization" className="border-t border-line pt-4">
          <ul className="grid gap-0.5">
            {item(`/o/${orgId}/projects`, "Projects", FolderKanban)}
            {(role === "owner" || role === "admin") && item(`/o/${orgId}/audit`, "Audit log", ScrollText)}
            {item(`/o/${orgId}/settings`, "Members and settings", Settings)}
          </ul>
        </nav>
      )}

      <div className="grid gap-1 border-t border-line px-1 pt-4 text-sm">
        {session.data && (
          <p className="truncate font-medium" title={session.data.user.email}>
            {session.data.user.email}
          </p>
        )}
        {role && <p className="text-ink-2">Signed in as {role}</p>}
        <Button variant="quiet" className="justify-self-start" busy={logout.isPending || logout.isSuccess} onClick={() => logout.mutate()}>
          <LogOut aria-hidden className="size-4" /> Sign out
        </Button>
        {logout.error && <Alert tone="bad">Sign-out failed. Try again.</Alert>}
      </div>
    </div>
  );
}
