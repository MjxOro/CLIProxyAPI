"use client";

import { useState, type FormEvent } from "react";
import { useHub } from "@/lib/hub-context";
import { Button, Card, ErrorNote, Input } from "./ui";

export function LoginCard({ message }: { readonly message: string }) {
  const { submitKey, hub } = useHub();
  const [key, setKey] = useState("");
  const [remember, setRemember] = useState(false);

  const onSubmit = (event: FormEvent) => {
    event.preventDefault();
    submitKey(key.trim(), remember);
    setKey("");
  };

  return (
    <Card>
      <h1 className="text-lg font-semibold">Management key</h1>
      <p className="mt-1 text-sm text-muted">
        The <code className="font-mono">management.secret-key</code> from the hub config. Not needed when you reach the hub through its Google sign-in.
      </p>
      <form onSubmit={onSubmit} className="mt-3 grid gap-3">
        <Input id="mgmt-key" label="Management key" type="password" autoComplete="current-password" required value={key} onChange={(e) => setKey(e.target.value)} placeholder="Management key" />
        <label className="flex min-h-11 items-center gap-2 text-sm">
          <input type="checkbox" className="size-5 accent-[var(--accent)]" checked={remember} onChange={(e) => setRemember(e.target.checked)} />
          Remember on this device
        </label>
        {message ? <ErrorNote>{message}</ErrorNote> : null}
        <Button type="submit" variant="primary" busy={hub.loading}>
          Open dashboard
        </Button>
      </form>
    </Card>
  );
}
