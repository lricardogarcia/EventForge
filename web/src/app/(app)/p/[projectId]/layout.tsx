"use client";

import { useParams } from "next/navigation";
import { Alert } from "@/components/ui";
import { useProject } from "@/lib/queries";

export default function ProjectLayout({ children }: { children: React.ReactNode }) {
  const { projectId } = useParams<{ projectId: string }>();
  const project = useProject(projectId);
  return (
    <>
      {project.data?.status === "archived" && (
        <div className="mb-6">
          <Alert tone="info">This project is archived. Its history stays readable, and new events are rejected.</Alert>
        </div>
      )}
      {children}
    </>
  );
}
