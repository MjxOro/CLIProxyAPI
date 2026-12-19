"use client";

import { ExternalLink } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import * as Result from "effect/Result";
import { errorMessage, run } from "@/lib/api/client";
import { cancelSession, pollStatus, startAuth, submitCallback, submitCode, type AuthUrl } from "@/lib/api/oauth";
import { FLOW_COPY, providerLabel } from "@/lib/domain";
import { useHub } from "@/lib/hub-context";
import { Button, Card, CopyButton, ErrorNote, Input, LinkButton, toneText } from "./ui";

interface Target {
  readonly id: number;
  readonly provider: string;
  /** Auth file to re-authorize; absent when adding a new subscription. */
  readonly name: string | undefined;
  readonly title: string | undefined;
}

interface FlowContext {
  readonly start: (provider: string, name?: string, title?: string) => void;
  readonly active: boolean;
}

const Context = createContext<FlowContext | undefined>(undefined);
const TargetContext = createContext<{ target: Target | undefined; close: () => void }>({ target: undefined, close: () => undefined });

/** Lives above the views so an in-progress sign-in survives switching tabs. */
export function FlowProvider({ children }: { readonly children: ReactNode }) {
  const [target, setTarget] = useState<Target | undefined>(undefined);
  const counter = useRef(0);
  const start = useCallback((provider: string, name?: string, title?: string) => {
    setTarget({ id: ++counter.current, provider, name, title });
  }, []);
  const close = useCallback(() => setTarget(undefined), []);
  const value = useMemo(() => ({ start, active: target !== undefined }), [start, target]);
  const targetValue = useMemo(() => ({ target, close }), [target, close]);
  return (
    <Context value={value}>
      <TargetContext value={targetValue}>{children}</TargetContext>
    </Context>
  );
}

export function useFlow(): FlowContext {
  const value = useContext(Context);
  if (!value) throw new Error("useFlow outside FlowProvider");
  return value;
}

export function FlowPanel() {
  const { target, close } = useContext(TargetContext);
  return target ? <Flow key={target.id} target={target} close={close} /> : null;
}

type Tone = "muted" | "ok" | "warn" | "bad";

function Flow({ target, close }: { readonly target: Target; readonly close: () => void }) {
  const { hub } = useHub();
  const refresh = hub.refresh;
  const headingRef = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    headingRef.current?.focus({ preventScroll: true });
    headingRef.current?.scrollIntoView({ block: "start" });
  }, [target.id]);
  const copy = FLOW_COPY[target.provider];
  const [started, setStarted] = useState<AuthUrl | undefined>(undefined);
  const [fatal, setFatal] = useState("");
  const [status, setStatus] = useState<{ text: string; tone: Tone }>({ text: "Waiting for you to sign in…", tone: "muted" });
  const [finished, setFinished] = useState(false);
  const [redirect, setRedirect] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const label = providerLabel(target.provider);

  useEffect(() => {
    let alive = true;
    void run(startAuth(target.provider, target.name)).then((result) => {
      if (!alive) return;
      if (Result.isSuccess(result)) setStarted(result.success);
      else setFatal(`Could not start sign-in: ${errorMessage(result.failure)}`);
    });
    return () => {
      alive = false;
    };
  }, [target]);

  const state = started?.state;
  useEffect(() => {
    if (!state || finished) return;
    let alive = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      const result = await run(pollStatus(state));
      if (!alive) return;
      if (Result.isSuccess(result)) {
        const { status: s, error, adoption_error, verification_error } = result.success;
        if (s === "ok") {
          const warning = adoption_error || verification_error;
          setStatus(
            warning
              ? { text: `Signed in, but: ${warning}`, tone: "warn" }
              : { text: "Signed in. The account is active.", tone: "ok" },
          );
          setFinished(true);
          refresh();
          return;
        }
        if (s === "error") {
          setStatus({ text: `Sign-in failed: ${error || "unknown error"}`, tone: "bad" });
          setFinished(true);
          return;
        }
      } else {
        setStatus({ text: `Checking sign-in failed: ${errorMessage(result.failure)}`, tone: "muted" });
      }
      timer = setTimeout(() => void poll(), 2000);
    };
    timer = setTimeout(() => void poll(), 2000);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [state, finished, refresh]);

  const cancel = async () => {
    if (state && !finished) await run(cancelSession(state));
    close();
  };

  const submit = async () => {
    const value = redirect.trim();
    if (!value || !started) return;
    setSubmitting(true);
    // A pasted address carries the state and code; a bare code (Google's page for agy) gets
    // this sign-in's state.
    const result = await run(value.includes("://") ? submitCallback(value) : submitCode(started.state, value));
    setSubmitting(false);
    setStatus(
      Result.isSuccess(result)
        ? { text: "Finishing sign-in…", tone: "muted" }
        : { text: `Callback rejected: ${errorMessage(result.failure)}`, tone: "bad" },
    );
  };

  const tone = status.tone === "muted" ? "text-muted" : toneText(status.tone);

  return (
    <Card className="mb-4 scroll-mt-16 border-info">
      <h2 ref={headingRef} tabIndex={-1} className="font-semibold outline-none">
        {target.name ? `Sign in again: ${target.title ?? target.name}` : `Add ${label}`}
      </h2>
      {fatal ? (
        <div className="mt-2 grid gap-3">
          <ErrorNote>{fatal}</ErrorNote>
          <div>
            <Button onClick={close}>Close</Button>
          </div>
        </div>
      ) : !started ? (
        <p role="status" className="mt-2 text-sm text-muted">
          Starting sign-in…
        </p>
      ) : (
        <div className="mt-2 grid gap-3 text-sm">
          <p>
            1. Open the sign-in page{target.name ? " and choose the same account." : " and approve access."}
            {copy ? ` ${copy.accountHint}` : ""}
          </p>
          <div className="flex flex-wrap gap-2">
            <LinkButton variant="primary" href={started.url} target="_blank" rel="noopener noreferrer">
              <ExternalLink aria-hidden className="size-4" />
              Open {label} sign-in
            </LinkButton>
            <CopyButton text={started.url} label="Copy link" />
          </div>
          {started.flow === "device" ? (
            started.user_code ? (
              <>
                <p>2. Enter this code when asked:</p>
                <p className="font-mono text-2xl font-semibold tracking-[0.12em]">{started.user_code}</p>
              </>
            ) : null
          ) : (
            <>
              <p>
                {copy?.codeOnPage
                  ? "2. After approving, Google shows an authorization code. Copy it and paste it here."
                  : "2. After approving, the browser tries to open a localhost address and fails. That is expected: copy the full address from the address bar and paste it here."}
              </p>
              <form
                className="flex flex-col gap-2 sm:flex-row"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
              >
                <Input
                  label={copy?.codeOnPage ? "Authorization code" : "Callback URL"}
                  type={copy?.codeOnPage ? "text" : "url"}
                  value={redirect}
                  onChange={(e) => setRedirect(e.target.value)}
                  placeholder={copy?.codeOnPage ? "4/0A…" : "http://localhost:…/callback?code=…"}
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                />
                <Button type="submit" variant="primary" busy={submitting} disabled={finished}>
                  Submit
                </Button>
              </form>
            </>
          )}
          <p role="status" className={tone}>
            {status.text}
          </p>
          <div>
            <Button variant={finished ? "primary" : "secondary"} onClick={() => void cancel()}>
              {finished ? "Done" : "Cancel"}
            </Button>
          </div>
        </div>
      )}
    </Card>
  );
}
