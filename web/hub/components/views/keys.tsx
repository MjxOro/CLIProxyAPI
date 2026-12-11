"use client";

import { Trash2 } from "lucide-react";
import { useState, type FormEvent } from "react";
import * as Result from "effect/Result";
import { errorMessage, run } from "@/lib/api/client";
import type { Machine } from "@/lib/api/hub";
import { createMachine, revokeMachine, type CreatedKey } from "@/lib/api/machines";
import { useNow } from "@/lib/hooks/useResource";
import { useHub, useHubData } from "@/lib/hub-context";
import { compact, isSet, local, relative } from "@/lib/format";
import { envBlock, setupScript } from "@/lib/setup-script";
import { UsageStats } from "../usage-stats";
import { Button, Card, Code, CopyButton, Empty, ErrorNote, Input, PageHeading, SectionTitle } from "../ui";

// The key is shown once; keep it across tab switches until the user presses Done.
let pendingKey: CreatedKey | undefined;

function KeyResult({ created, onDone }: { readonly created: CreatedKey; readonly onDone: () => void }) {
  const base = window.location.origin;
  const script = setupScript(base, created.key);
  const env = envBlock(base, created.key);
  return (
    <Card className="mt-4 border-ok">
      <h2 className="font-semibold text-ok">{created.hint} created</h2>
      <p className="mt-1 text-sm">Copy what you need now; the key is not shown again.</p>
      <h3 className="mt-3 text-sm font-semibold">API key</h3>
      <Code>{created.key}</Code>
      <CopyButton text={created.key} />
      <h3 className="mt-4 text-sm font-semibold">Servers and agents (environment)</h3>
      <Code>{env}</Code>
      <CopyButton text={env} />
      <h3 className="mt-4 text-sm font-semibold">Claude Code / Codex on a workstation (macOS or Linux, needs python3)</h3>
      <Code>{script}</Code>
      <div className="flex flex-wrap gap-2">
        <CopyButton text={script} />
        <Button variant="primary" onClick={onDone}>
          Done
        </Button>
      </div>
    </Card>
  );
}

function KeyCard({ machine, now, onError }: { readonly machine: Machine; readonly now: number; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const seen = isSet(machine.last_seen);
  const revoke = async () => {
    if (!window.confirm(`Revoke ${machine.key}? Anything using it stops working immediately.`)) return;
    setBusy(true);
    const result = await run(revokeMachine(machine.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Revoke failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="break-all font-semibold">{machine.key}</div>
        <span className="text-sm text-muted" title={local(machine.last_seen)}>
          {seen ? `used ${relative(machine.last_seen, now)}` : "never used"}
        </span>
      </div>
      {seen ? (
        <>
          <div className="mt-1 break-all text-sm text-muted">{[machine.last_ip, machine.user_agent].filter(Boolean).join(" · ")}</div>
          <div className="mt-3">
            <UsageStats usage={machine.usage} extra={[["Authenticated calls", compact(machine.requests)]]} />
          </div>
        </>
      ) : null}
      <div className="mt-3">
        <Button variant="danger" busy={busy} onClick={() => void revoke()}>
          <Trash2 aria-hidden className="size-4" />
          Revoke
        </Button>
      </div>
    </Card>
  );
}

export function KeysView() {
  const hub = useHubData();
  const { hub: resource } = useHub();
  const now = useNow(15_000);
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [created, setCreated] = useState<CreatedKey | undefined>(() => pendingKey);

  const create = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    const result = await run(createMachine(name.trim().toLowerCase()));
    setBusy(false);
    if (Result.isSuccess(result)) {
      pendingKey = result.success;
      setCreated(result.success);
      setName("");
      setError("");
      resource.refresh();
    } else setError(`Could not create the key: ${errorMessage(result.failure)}`);
  };

  return (
    <>
      <PageHeading title="API keys" />
      <Card>
        <h2 className="font-semibold">Create an API key</h2>
        <p className="mt-1 text-sm text-muted">One key per machine, server or agent, so each can be revoked alone. The key is shown once.</p>
        <form onSubmit={(e) => void create(e)} className="mt-3 flex flex-col gap-2 sm:flex-row">
          <Input
            id="key-name"
            label="Key name"
            type="text"
            placeholder="laptop, build-server, agent-1"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            required
            maxLength={24}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <Button type="submit" variant="primary" busy={busy}>
            Create
          </Button>
        </form>
        {error ? (
          <div className="mt-2">
            <ErrorNote>{error}</ErrorNote>
          </div>
        ) : null}
      </Card>
      {created ? (
        <KeyResult
          created={created}
          onDone={() => {
            pendingKey = undefined;
            setCreated(undefined);
          }}
        />
      ) : null}
      <SectionTitle>Keys</SectionTitle>
      {hub.machines.length === 0 ? (
        <Empty title="No API keys yet" />
      ) : (
        <div className="grid gap-3 xl:grid-cols-2">
          {hub.machines.map((m) => (
            <KeyCard key={m.id} machine={m} now={now} onError={setError} />
          ))}
        </div>
      )}
    </>
  );
}
