"use client";

import { useRouter } from "next/navigation";
import { useEffect } from "react";
import { EmptyState, QueryState } from "@/components/ui";
import { useOrganizations } from "@/lib/queries";

/** Sends people to the projects of their first organization. */
export default function Home() {
  const organizations = useOrganizations();
  const router = useRouter();
  const first = organizations.data?.[0]?.id;
  useEffect(() => {
    if (first) router.replace(`/o/${first}/projects`);
  }, [first, router]);
  return (
    <QueryState
      query={organizations}
      empty={{
        when: (d) => d.length === 0,
        show: (
          <EmptyState title="No organization yet">
            <p>Your account is not a member of any organization. Ask an owner to add you.</p>
          </EmptyState>
        ),
      }}
    >
      {() => null}
    </QueryState>
  );
}
