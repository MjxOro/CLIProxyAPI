"use client";

import { ExternalLink, RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import * as Result from "effect/Result";
import { cancelAgyLogin, fetchAgy, fetchAgyLogin, fetchAgyModels, refreshAgyModels, startAgyLogin, submitAgyCode, type AgyLogin } from "@/lib/api/agy";
import { errorMessage, run } from "@/lib/api/client";
import { isNotFound } from "@/lib/api/errors";
import { useResource } from "@/lib/hooks/useResource";
import { Button, Card, CopyButton, ErrorNote, Input, LinkButton, Pill, Skeleton } from "./ui";

const ACTIVE = ["starting", "waiting_code", "verifying"];

// The host's agent CLIs sign in through a helper on the host: the link opens Google's page, and the code
// it shows is typed into agy, which keeps the login.
export function AgyLoginPanel({ initial, onDone }: { readonly initial: AgyLogin; readonly onDone: (signedIn: boolean) => void }) {
  const [login, setLogin] = useState<AgyLogin>(initial);
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const state = login.state;

  useEffect(() => {
    if (state === "done") {
      onDone(true);
      return;
    }
    if (state !== "starting" && state !== "verifying") return;
    let alive = true;
    timer.current = setTimeout(async () => {
      const result = await run(fetchAgyLogin);
      if (!alive) return;
      setLogin(Result.isSuccess(result) ? result.success : { state: "error", error: errorMessage(result.failure) });
    }, 2000);
    return () => {
      alive = false;
      clearTimeout(timer.current);
    };
  }, [state, login, onDone]);

  const close = async () => {
    await run(cancelAgyLogin);
    onDone(false);
  };

  const submit = async () => {
    const value = code.trim();
    if (!value) return;
    setBusy(true);
    const result = await run(submitAgyCode(value));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setError("");
      setLogin(result.success);
    } else setError(`Code rejected: ${errorMessage(result.failure)}`);
  };

  return (
    <div className="mt-4 grid gap-3 border-t border-line pt-4 text-sm">
      {state === "starting" ? <p className="text-muted">Starting agy on the hub box…</p> : null}
      {state === "waiting_code" ? (
        <>
          <p>1. Open the Google sign-in and approve with the account agy should use.</p>
          {login.url ? (
            <div className="flex flex-wrap gap-2">
              <LinkButton variant="primary" href={login.url} target="_blank" rel="noopener noreferrer">
                <ExternalLink aria-hidden className="size-4" />
                Open Google sign-in
              </LinkButton>
              <CopyButton text={login.url} label="Copy link" />
            </div>
          ) : null}
          <p>2. Google&apos;s page then shows an authorization code. Paste it here; the whole page address works too.</p>
          <form
            className="flex flex-col gap-2 sm:flex-row"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <Input label="Authorization code" type="text" value={code} onChange={(e) => setCode(e.target.value)} placeholder="Code from Google's page, or the whole address" autoComplete="off" autoCapitalize="none" spellCheck={false} />
            <Button type="submit" variant="primary" busy={busy}>
              Submit
            </Button>
          </form>
        </>
      ) : null}
      {state === "verifying" ? <p className="text-muted">Signing agy in…</p> : null}
      {state === "error" ? <ErrorNote>Sign-in failed: {login.error}</ErrorNote> : null}
      {error ? <ErrorNote>{error}</ErrorNote> : null}
      <div>
        <Button onClick={() => void close()}>{state === "error" ? "Close" : "Cancel"}</Button>
      </div>
    </div>
  );
}


interface AgyCardProps {
  readonly title: string;
  readonly subtitle: string;
  /** Incrementing this starts the sign-in (used by the Add-a-subscription button). */
  readonly signal?: number;
  /** Refresh the model list once when the card loads and agy is signed in. */
  readonly silentRefresh?: boolean;
}

/** agy status, sign-in flow and served-model list. Shared by Subscriptions and Agents. */
export function AgyCard({ title, subtitle, signal = 0, silentRefresh = false }: AgyCardProps) {
  // Slow on the hub side (runs `agy models`): loaded once per visit, refreshed by hand, never polled.
  const agy = useResource(() => fetchAgy, []);
  const models = useResource(() => fetchAgyModels, []);
  const [login, setLogin] = useState<AgyLogin | undefined>(undefined);
  const [startError, setStartError] = useState("");
  const [starting, setStarting] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [modelError, setModelError] = useState("");
  const [notice, setNotice] = useState("");
  const silentDone = useRef(false);
  const status = agy.data;
  const refreshModels = models.refresh;
  const refreshStatus = agy.refresh;

  const syncModels = async (): Promise<number | undefined> => {
    setRefreshing(true);
    const result = await run(refreshAgyModels);
    setRefreshing(false);
    if (!Result.isSuccess(result)) {
      setModelError(`Could not refresh models: ${errorMessage(result.failure)}`);
      return undefined;
    }
    setModelError("");
    refreshModels();
    return result.success.models.length;
  };

  // Resume a login already in progress on the hub.
  const resumed = status?.login;
  useEffect(() => {
    if (resumed && ACTIVE.includes(resumed.state)) setLogin(resumed);
  }, [resumed]);

  const signedIn = status?.signed_in === true;
  useEffect(() => {
    if (!silentRefresh || !signedIn || silentDone.current) return;
    silentDone.current = true;
    void run(refreshAgyModels).then((result) => {
      if (Result.isSuccess(result)) refreshModels();
    });
  }, [silentRefresh, signedIn, refreshModels]);

  const start = async () => {
    setStarting(true);
    setNotice("");
    const result = await run(startAgyLogin);
    setStarting(false);
    if (!Result.isSuccess(result)) return setStartError(`Could not start the agy sign-in: ${errorMessage(result.failure)}`);
    setStartError("");
    if (result.success.state === "done") return refreshStatus();
    setLogin(result.success);
  };

  const startRef = useRef(start);
  useEffect(() => {
    startRef.current = start;
  });
  useEffect(() => {
    if (signal > 0) void startRef.current();
  }, [signal]);

  const done = async (signedInNow: boolean) => {
    setLogin(undefined);
    refreshStatus();
    if (!signedInNow) return;
    const count = await syncModels();
    setNotice(count === undefined ? "Signed in." : `Signed in. ${count} ${count === 1 ? "model is" : "models are"} now available.`);
  };

  let pill: { label: string; tone: "ok" | "warn" | "bad" } = { label: "Not signed in", tone: "warn" };
  if (agy.error) pill = { label: "Helper unavailable", tone: "bad" };
  else if (status && !status.installed) pill = { label: "Not installed", tone: "warn" };
  else if (status?.signed_in) pill = { label: "Signed in", tone: "ok" };

  const detail = agy.error ? errorMessage(agy.error) : (status && !status.signed_in && status.detail) || "";
  const list = models.data?.models ?? [];
  const modelsMissing = isNotFound(models.error);

  if (!status && !agy.error) return <Skeleton className="h-28" />;

  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <h2 className="font-semibold">{title}</h2>
          <p className="text-sm text-muted">{subtitle}</p>
        </div>
        <Pill tone={pill.tone}>{pill.label}</Pill>
      </div>
      {detail ? <p className="mt-2 text-sm text-muted">{detail}</p> : null}
      {notice ? (
        <p role="status" className="mt-2 text-sm text-ok">
          {notice}
        </p>
      ) : null}
      {startError ? (
        <div className="mt-2">
          <ErrorNote>{startError}</ErrorNote>
        </div>
      ) : null}

      {!modelsMissing ? (
        <div className="mt-3 text-sm">
          <p>
            <span className="font-semibold tabular-nums">{list.length}</span> {list.length === 1 ? "model" : "models"} served as agy/…
          </p>
          {list.length > 0 ? (
            <details className="mt-1">
              <summary className="flex min-h-11 items-center font-medium">Show model ids</summary>
              <ul className="grid gap-1 pb-1">
                {list.map((m) => (
                  <li key={m.id} className="break-all font-mono text-xs">
                    {m.id}
                    {m.name ? <span className="font-sans text-muted"> · {m.name}</span> : null}
                  </li>
                ))}
              </ul>
            </details>
          ) : null}
        </div>
      ) : null}
      {modelError ? (
        <div className="mt-2">
          <ErrorNote>{modelError}</ErrorNote>
        </div>
      ) : null}

      {!login ? (
        <div className="mt-3 flex flex-wrap gap-2">
          {status?.installed && !agy.error ? (
            <Button variant={signedIn ? "secondary" : "primary"} busy={starting} onClick={() => void start()}>
              {signedIn ? "Sign in again" : "Sign in"}
            </Button>
          ) : null}
          {signedIn && !modelsMissing ? (
            <Button busy={refreshing} onClick={() => void syncModels()}>
              {refreshing ? null : <RefreshCw aria-hidden className="size-4" />}
              Refresh models
            </Button>
          ) : null}
          <Button busy={agy.loading} onClick={agy.refresh}>
            Check status
          </Button>
        </div>
      ) : (
        <AgyLoginPanel initial={login} onDone={(ok) => void done(ok)} />
      )}
    </Card>
  );
}
