"use client";

import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { Alert, Button, Field, Input } from "@/components/ui";
import { api, asApiError, unwrap } from "@/lib/api";
import { loadPage } from "@/lib/navigate";

export function LoginForm({ next }: { next: string }) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const login = useMutation({
    mutationFn: () => unwrap(api.POST("/api/v1/auth/login", { body: { email, password } })),
    onSuccess: () => loadPage(next),
  });
  const error = login.error && asApiError(login.error);
  return (
    // method="post" keeps the password out of the address if scripts fail to load.
    <form
      method="post"
      className="grid gap-4"
      onSubmit={(e) => {
        e.preventDefault();
        login.mutate();
      }}
    >
      {error && (
        <Alert tone="bad">
          {error.status === 401
            ? "The email or password is incorrect."
            : error.status === 429
              ? "Too many attempts. Wait up to 15 minutes and try again."
              : error.message}
        </Alert>
      )}
      <Field label="Email">
        <Input type="email" name="email" autoComplete="username" required maxLength={254} value={email} onChange={(e) => setEmail(e.target.value)} />
      </Field>
      <Field label="Password">
        <Input type="password" name="password" autoComplete="current-password" required maxLength={256} value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <Button type="submit" variant="primary" busy={login.isPending || login.isSuccess}>
        Sign in
      </Button>
    </form>
  );
}
