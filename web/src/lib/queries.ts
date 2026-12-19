"use client";

import { useQuery } from "@tanstack/react-query";
import { api, unwrap, type Role } from "./api";

export const useSession = () => useQuery({ queryKey: ["me"], queryFn: () => unwrap(api.GET("/api/v1/auth/me")), staleTime: 60_000 });

export const useOrganizations = () =>
  useQuery({ queryKey: ["organizations"], queryFn: async () => (await unwrap(api.GET("/api/v1/organizations"))).data, staleTime: 30_000 });

export const useProjects = (orgId: string | undefined) =>
  useQuery({
    queryKey: ["projects", orgId],
    enabled: !!orgId,
    queryFn: async () => (await unwrap(api.GET("/api/v1/organizations/{orgId}/projects", { params: { path: { orgId: orgId! } } }))).data,
  });

export const useProject = (projectId: string | undefined) =>
  useQuery({
    queryKey: ["project", projectId],
    enabled: !!projectId,
    queryFn: () => unwrap(api.GET("/api/v1/projects/{projectId}", { params: { path: { projectId: projectId! } } })),
    staleTime: 10_000,
  });

export const useEndpoints = (projectId: string) =>
  useQuery({
    queryKey: ["endpoints", projectId],
    queryFn: async () => (await unwrap(api.GET("/api/v1/projects/{projectId}/endpoints", { params: { path: { projectId } } }))).data,
  });

/** The caller's role in an organization, or undefined while loading. */
export function useRole(orgId: string | undefined): Role | undefined {
  return useOrganizations().data?.find((o) => o.id === orgId)?.role;
}

/** Whether the caller may change resources of a project. The API decides; this only hides controls. */
export function useCanManage(projectId: string): boolean {
  const role = useRole(useProject(projectId).data?.organization_id);
  return role === "owner" || role === "admin";
}
