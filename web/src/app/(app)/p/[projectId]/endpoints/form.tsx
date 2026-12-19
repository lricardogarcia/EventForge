"use client";

import { useState } from "react";
import { Button, DialogActions, Field, fieldError, FormError, Input } from "@/components/ui";

export type EndpointValues = { name: string; url: string; max_attempts: number | null };

export function EndpointForm({ initial, error, busy, submit, onSubmit, onCancel }: {
  initial: EndpointValues;
  error: unknown;
  busy: boolean;
  submit: string;
  onSubmit: (v: EndpointValues) => void;
  onCancel: () => void;
}) {
  const [name, setName] = useState(initial.name);
  const [url, setUrl] = useState(initial.url);
  const [attempts, setAttempts] = useState(initial.max_attempts?.toString() ?? "");
  return (
    <form
      className="grid gap-4"
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit({ name, url, max_attempts: attempts === "" ? null : Number(attempts) });
      }}
    >
      <FormError error={error} fields={["name", "url", "max_attempts"]} />
      <Field label="Name" error={fieldError(error, "name")}>
        <Input required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="URL" hint="Use https and a public host. Private and internal addresses are refused." error={fieldError(error, "url")}>
        <Input type="url" required maxLength={2048} spellCheck={false} placeholder="https://hooks.example.com/orders" value={url} onChange={(e) => setUrl(e.target.value)} />
      </Field>
      <Field label="Maximum attempts (optional)" hint="1 to 20. The server default applies when empty." error={fieldError(error, "max_attempts")}>
        <Input type="number" min={1} max={20} step={1} value={attempts} onChange={(e) => setAttempts(e.target.value)} />
      </Field>
      <DialogActions>
        <Button onClick={onCancel}>Cancel</Button>
        <Button type="submit" variant="primary" busy={busy}>
          {submit}
        </Button>
      </DialogActions>
    </form>
  );
}
