import { Wordmark } from "@/components/wordmark";
import { LoginForm } from "./form";

/** Only paths inside this application may follow a sign-in. */
function safePath(next: string | string[] | undefined): string {
  const base = "http://self.invalid";
  if (typeof next !== "string" || !next.startsWith("/") || !URL.canParse(next, base)) return "/";
  const url = new URL(next, base);
  return url.origin === base && !url.pathname.startsWith("//") ? url.pathname + url.search : "/";
}

export default async function LoginPage({ searchParams }: { searchParams: Promise<{ next?: string | string[] }> }) {
  return (
    <main className="mx-auto grid min-h-dvh max-w-sm content-center gap-8 px-4 py-10">
      <title>Sign in · EventForge</title>
      <Wordmark />
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">Sign in</h1>
        <p className="mt-1 text-ink-2">Follow your events from ingestion to delivery.</p>
      </div>
      <LoginForm next={safePath((await searchParams).next)} />
      <details className="text-sm text-ink-2">
        <summary className="font-medium text-ink">First time here?</summary>
        <p className="mt-2">Accounts are created on the server, never from this page. Create the first one from the repository folder:</p>
        <pre className="mt-2 rounded-lg bg-sunken p-3 break-words whitespace-pre-wrap text-ink">
          docker compose run --rm cli bootstrap --email you@example.com --organization &quot;Acme&quot;
        </pre>
      </details>
    </main>
  );
}
