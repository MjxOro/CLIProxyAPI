"use client";

import { ChevronDown, Plus, Trash2, X } from "lucide-react";
import { useMutation } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent } from "react";
import { errorMessage, run } from "@/lib/api/client";
import type { Machine } from "@/lib/api/hub";
import { approveDevice, denyDevice, lookupDevice, type DeviceLoginLookup } from "@/lib/api/device";
import { createMachine, revokeMachine, type CreatedKey } from "@/lib/api/machines";
import { useNow } from "@/lib/hooks/useNow";
import type { ApiError } from "@/lib/api/errors";
import * as Result from "effect/Result";
import { useHub, useHubData } from "@/lib/hub-context";
import { apiQueryFn } from "@/lib/query";
import { compact, isSet, local, relative } from "@/lib/format";
import { envBlock, setupScript } from "@/lib/setup-script";
import { Button, Card, Code, CopyButton, Empty, ErrorNote, Input, PageHeading, Panel, StatusDot } from "../ui";

// The key is shown once; keep it across tab switches until the user presses Done.
let pendingKey: CreatedKey | undefined;

function KeyResult({ created, onDone }: { readonly created: CreatedKey; readonly onDone: () => void }) {
  const base = window.location.origin;
  const script = setupScript(base, created.key);
  const env = envBlock(base, created.key);
  const [tab, setTab] = useState<"key" | "env" | "cli">("key");
  const text = tab === "key" ? created.key : tab === "env" ? env : script;
  return (
    <Card className="mb-4 border-accent/60">
      <div className="flex items-start justify-between gap-2">
        <div>
          <h2 className="font-medium text-ok">{created.hint} created</h2>
          <p className="text-[12px] text-muted">Copy it now; the key is not shown again.</p>
        </div>
        <Button variant="ghost" onClick={onDone} aria-label="Dismiss">
          <X aria-hidden className="size-4" />
        </Button>
      </div>
      <div className="mt-3 inline-flex rounded-md border border-line bg-bg p-0.5" role="tablist" aria-label="Key format">
        {(
          [
            ["key", "API key"],
            ["env", "Env"],
            ["cli", "Claude Code / Codex setup"],
          ] as const
        ).map(([id, label]) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={tab === id}
            onClick={() => setTab(id)}
            className={`min-h-8 rounded px-2.5 text-[12px] font-medium transition-colors duration-150 ${tab === id ? "bg-surface text-fg" : "text-muted hover:text-fg"}`}
          >
            {label}
          </button>
        ))}
      </div>
      <Code>{text}</Code>
      <div className="flex flex-wrap gap-2">
        <CopyButton text={text} />
        <Button variant="primary" onClick={onDone}>
          Done
        </Button>
      </div>
    </Card>
  );
}

function KeyRow({ machine, now, onError }: { readonly machine: Machine; readonly now: number; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [open, setOpen] = useState(false);
  const seen = isSet(machine.last_seen);
  const revokeMutation = useMutation<unknown, ApiError, void>({
    mutationFn: () => apiQueryFn(revokeMachine(machine.id)),
    onSuccess: () => {
      onError("");
      hub.refresh();
    },
    onError: (failure) => onError(`Revoke failed: ${errorMessage(failure)}`),
  });
  const busy = revokeMutation.isPending;
  const revoke = async () => {
    if (!window.confirm(`Revoke ${machine.key}? Anything using it stops working immediately.`)) return;
    revokeMutation.mutate();
  };
  return (
    <li className="px-4 py-2.5">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <button type="button" onClick={() => setOpen((v) => !v)} aria-expanded={open} className="flex min-w-0 flex-1 items-center gap-2 text-left">
          <StatusDot tone={seen ? "ok" : "info"} />
          <span className="tnum truncate text-[13px] font-medium">{machine.key}</span>
          <ChevronDown aria-hidden className={`size-3.5 shrink-0 text-muted transition-transform duration-150 ${open ? "rotate-180" : ""}`} />
        </button>
        <span className="tnum shrink-0 text-[12px] text-muted" title={local(machine.last_seen)}>
          {seen ? relative(machine.last_seen, now) : "never"}
        </span>
        <span className="tnum hidden shrink-0 text-[12px] text-muted sm:inline">{compact(machine.requests)} calls</span>
        <Button variant="danger" busy={busy} onClick={() => void revoke()} className="min-h-8 px-2">
          <Trash2 aria-hidden className="size-3.5" />
          Revoke
        </Button>
      </div>
      {open ? (
        <div className="mt-2 grid gap-1 pl-3.5 text-[12px] text-muted">
          <div className="tnum break-all">{[machine.last_ip, machine.user_agent].filter(Boolean).join(" · ") || "No client details yet"}</div>
          <div className="tnum">
            {compact(machine.usage?.requests)} requests
            {machine.usage?.failures ? ` (${compact(machine.usage.failures)} failed)` : ""} · in/out {compact(machine.usage?.input_tokens)} /{" "}
            {compact(machine.usage?.output_tokens)} · cache r/w {compact(machine.usage?.cache_read_tokens)} /{" "}
            {compact(machine.usage?.cache_write_tokens)}
          </div>
        </div>
      ) : null}
    </li>
  );
}

function DeviceApprovalCard() {
  const { hub: resource } = useHub();
  const [userCode, setUserCode] = useState("");
  const [lookup, setLookup] = useState<DeviceLoginLookup | undefined>(undefined);
  const [machineName, setMachineName] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState("");

  const load = async (raw: string) => {
    const code = raw.trim().toUpperCase();
    if (!code) return;
    setError("");
    setDone("");
    setBusy(true);
    const result = await run(lookupDevice(code));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setLookup(result.success);
      if (result.success.name) setMachineName(result.success.name);
    } else {
      setLookup(undefined);
      setError(`No pending sign-in for ${code}: ${errorMessage(result.failure)}`);
    }
  };

  useEffect(() => {
    const code = new URLSearchParams(window.location.search).get("code");
    if (!code) return;
    const normalized = code.trim().toUpperCase();
    setUserCode(normalized);
    void load(normalized);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const approve = async (event: FormEvent) => {
    event.preventDefault();
    if (!lookup) return;
    setBusy(true);
    const result = await run(approveDevice(lookup.user_code, machineName.trim().toLowerCase()));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setDone(`Approved ${lookup.user_code} for ${machineName.trim().toLowerCase()}. The terminal will finish signing in.`);
      setLookup(undefined);
      resource.refresh();
    } else {
      setError(`Approve failed: ${errorMessage(result.failure)}`);
    }
  };

  const deny = async () => {
    if (!lookup) return;
    setBusy(true);
    const result = await run(denyDevice(lookup.user_code));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setDone(`Denied ${lookup.user_code}.`);
      setLookup(undefined);
    } else {
      setError(`Deny failed: ${errorMessage(result.failure)}`);
    }
  };

  return (
    <Card className="mb-4">
      <h2 className="font-medium">Approve a terminal sign-in</h2>
      <p className="mt-1 text-[12px] text-muted">
        Run <code className="font-mono">cliproxy-login</code> on a machine, then approve the code it shows here.
      </p>
      <form
        className="mt-3 flex flex-col gap-2 sm:flex-row"
        onSubmit={(e) => {
          e.preventDefault();
          void load(userCode);
        }}
      >
        <Input
          id="device-code"
          label="Code"
          type="text"
          placeholder="XXXX-XXXX"
          autoCapitalize="characters"
          autoComplete="off"
          spellCheck={false}
          value={userCode}
          onChange={(e) => setUserCode(e.target.value)}
        />
        <Button type="submit" variant="secondary" busy={busy}>
          Look up
        </Button>
      </form>
      {error ? (
        <div className="mt-3">
          <ErrorNote>{error}</ErrorNote>
        </div>
      ) : null}
      {done ? <p className="mt-3 text-[13px] text-ok">{done}</p> : null}
      {lookup ? (
        <form className="mt-3 grid gap-3 border-t border-line pt-3" onSubmit={(e) => void approve(e)}>
          <p className="text-[13px]">
            Code <code className="font-mono">{lookup.user_code}</code> is {lookup.state}
            {lookup.expires_at ? ` (expires ${local(lookup.expires_at)})` : ""}.
          </p>
          <Input
            id="device-name"
            label="Machine name"
            type="text"
            placeholder="laptop"
            required
            maxLength={24}
            value={machineName}
            onChange={(e) => setMachineName(e.target.value)}
          />
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="primary" busy={busy}>
              Approve
            </Button>
            <Button type="button" variant="danger" busy={busy} onClick={() => void deny()}>
              Deny
            </Button>
          </div>
        </form>
      ) : null}
    </Card>
  );
}

export function KeysView() {
  const hub = useHubData();
  const { hub: resource } = useHub();
  const now = useNow(15_000);
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<CreatedKey | undefined>(() => pendingKey);

  const createMutation = useMutation<CreatedKey, ApiError, string>({
    mutationFn: (keyName) => apiQueryFn(createMachine(keyName)),
    onSuccess: (createdKey) => {
      pendingKey = createdKey;
      setCreated(createdKey);
      setName("");
      setError("");
      setCreating(false);
      resource.refresh();
    },
    onError: (failure) => setError(`Could not create the key: ${errorMessage(failure)}`),
  });
  const busy = createMutation.isPending;

  const create = async (event: FormEvent) => {
    event.preventDefault();
    createMutation.mutate(name.trim().toLowerCase());
  };

  return (
    <>
      <PageHeading title="API keys" sub="One key per machine, server or agent; revoke each on its own">
        <Button variant="primary" onClick={() => setCreating((v) => !v)} aria-expanded={creating}>
          {creating ? <X aria-hidden className="size-4" /> : <Plus aria-hidden className="size-4" />}
          {creating ? "Close" : "New key"}
        </Button>
      </PageHeading>

      <DeviceApprovalCard />
      {creating ? (
        <Card className="mb-4">
          <form onSubmit={(e) => void create(e)} className="flex flex-col gap-2 sm:flex-row">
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
        </Card>
      ) : null}
      {error ? (
        <div className="mb-3">
          <ErrorNote>{error}</ErrorNote>
        </div>
      ) : null}
      {created ? (
        <KeyResult
          created={created}
          onDone={() => {
            pendingKey = undefined;
            setCreated(undefined);
          }}
        />
      ) : null}

      <div className="mb-2 mt-2 flex items-baseline justify-between gap-2">
        <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Active keys</h2>
        <span className="tnum text-[11px] text-muted">{hub.machines.length}</span>
      </div>
      {hub.machines.length === 0 ? (
        <Empty title="No API keys yet">Use New key above to create one for a machine or agent.</Empty>
      ) : (
        <Panel>
          <ul className="divide-y divide-line">
            {hub.machines.map((m) => (
              <KeyRow key={m.id} machine={m} now={now} onError={setError} />
            ))}
          </ul>
        </Panel>
      )}
    </>
  );
}
