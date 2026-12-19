"use client";

import { Button, EmptyState } from "@/components/ui";

export default function ErrorPage({ reset }: { reset: () => void }) {
  return (
    <main className="mx-auto max-w-xl px-4 py-20">
      <EmptyState
        title="This page stopped working"
        action={
          <Button variant="primary" onClick={reset}>
            Try again
          </Button>
        }
      >
        <p>An unexpected error occurred in the dashboard. Your events and deliveries are not affected.</p>
      </EmptyState>
    </main>
  );
}
