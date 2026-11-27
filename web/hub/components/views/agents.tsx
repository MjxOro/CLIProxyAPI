"use client";

import { ExternalLink, RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import * as Result from "effect/Result";
import { cancelAgyLogin, fetchAgy, fetchAgyLogin, startAgyLogin, submitAgyCode, type AgyLogin } from "@/lib/api/agy";
import { errorMessage, run } from "@/lib/api/client";
import { useResource } from "@/lib/hooks/useResource";
import { Button, Card, CopyButton, ErrorNote, Input, LinkButton, PageHeading, Pill, Skeleton } from "../ui";

const ACTIVE = ["starting", "waiting_code", "verifying"];

// The host's agent CLIs sign in through a helper on the host: the link opens Google's page, and the code
// it shows is typed into agy, which keeps the login.
function AgyLoginPanel({ initial, onDone }: { readonly initial: AgyLogin; readonly onDone: () => void }) {
  const [login, setLogin] = useState<AgyLogin>(initial);
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const state = login.state;

  useEffect(() => {
    if (state === "done") {
      onDone();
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
    onDone();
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

export function AgentsView() {
  // Slow on the hub side (runs `agy models`): loaded once per visit, refreshed by hand, never polled.
  const agy = useResource(() => fetchAgy, []);
  const [login, setLogin] = useState<AgyLogin | undefined>(undefined);
  const [startError, setStartError] = useState("");
  const [starting, setStarting] = useState(false);
  const status = agy.data;

  // Resume a login already in progress on the hub.
  const resumed = status?.login;
  useEffect(() => {
    if (resumed && ACTIVE.includes(resumed.state)) setLogin(resumed);
  }, [resumed]);

  const start = async () => {
    setStarting(true);
    const result = await run(startAgyLogin);
    setStarting(false);
    if (!Result.isSuccess(result)) return setStartError(`Could not start the agy sign-in: ${errorMessage(result.failure)}`);
    setStartError("");
    if (result.success.state === "done") return agy.refresh();
    setLogin(result.success);
  };

  const done = () => {
    setLogin(undefined);
    agy.refresh();
  };

  let pill: { label: string; tone: "ok" | "warn" | "bad" } = { label: "Not signed in", tone: "warn" };
  if (agy.error) pill = { label: "Unavailable", tone: "bad" };
  else if (status && !status.installed) pill = { label: "Not installed", tone: "warn" };
  else if (status?.signed_in) pill = { label: "Signed in", tone: "ok" };

  const detail = agy.error ? errorMessage(agy.error) : (status && !status.signed_in && status.detail) || "";

  return (
    <>
      <PageHeading title="Agents on this box">
        <Button onClick={agy.refresh} busy={agy.loading} aria-label="Check agent status">
          {agy.loading ? null : <RefreshCw aria-hidden className="size-4" />}
          Check status
        </Button>
      </PageHeading>
      {!status && !agy.error ? (
        <Skeleton className="h-28" />
      ) : (
        <Card>
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <h2 className="font-semibold">Antigravity CLI (agy)</h2>
              <p className="text-sm text-muted">Runs on the hub box; use it from tern or herdr. Google&apos;s own program signs in and keeps the login.</p>
            </div>
            <Pill tone={pill.tone}>{pill.label}</Pill>
          </div>
          {detail ? <p className="mt-2 text-sm text-muted">{detail}</p> : null}
          {startError ? (
            <div className="mt-2">
              <ErrorNote>{startError}</ErrorNote>
            </div>
          ) : null}
          {!agy.error && status?.installed && !status.signed_in && !login ? (
            <div className="mt-3">
              <Button variant="primary" busy={starting} onClick={() => void start()}>
                Sign in
              </Button>
            </div>
          ) : null}
          {login ? <AgyLoginPanel initial={login} onDone={done} /> : null}
        </Card>
      )}
    </>
  );
}
