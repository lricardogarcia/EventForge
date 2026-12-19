import { ButtonLink, EmptyState } from "@/components/ui";

export default function NotFound() {
  return (
    <main className="mx-auto max-w-xl px-4 py-20">
      <title>Page not found · EventForge</title>
      <EmptyState title="Page not found" action={<ButtonLink href="/">Go to your projects</ButtonLink>}>
        <p>The address does not match any page.</p>
      </EmptyState>
    </main>
  );
}
