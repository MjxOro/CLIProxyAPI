"use client";

import { Trash2 } from "lucide-react";
import { useState, type FormEvent } from "react";
import * as Result from "effect/Result";
import { errorMessage, run } from "@/lib/api/client";
import { addGeminiKey, removeGeminiKey } from "@/lib/api/gemini";
import type { GeminiKey } from "@/lib/api/hub";
import { useHub, useHubData } from "@/lib/hub-context";
import { Button, Card, Empty, ErrorNote, Input, PageHeading, SectionTitle } from "../ui";

function KeyRow({ entry, onError }: { readonly entry: GeminiKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    if (!window.confirm(`Remove Gemini key ${entry.hint}? Gemini requests stop using it immediately.`)) return;
    setBusy(true);
    const result = await run(removeGeminiKey(entry.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Remove failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card className="flex items-center justify-between gap-3">
      <div className="min-w-0">
        <div className="break-all font-semibold">{entry.hint}</div>
        <div className="break-all text-xs text-muted">gemini · {entry.base_url || "Google AI Studio"}</div>
      </div>
      <Button variant="danger" busy={busy} onClick={() => void remove()}>
        <Trash2 aria-hidden className="size-4" />
        Remove
      </Button>
    </Card>
  );
}

export function GeminiView() {
  const hub = useHubData();
  const { hub: resource } = useHub();
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const add = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    const result = await run(addGeminiKey(key.trim()));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setKey("");
      setError("");
      resource.refresh();
    } else setError(`Could not add the Gemini key: ${errorMessage(result.failure)}`);
  };

  return (
    <>
      <PageHeading title="Gemini keys" />
      <Card>
        <h2 className="font-semibold">Gemini (API key)</h2>
        <p className="mt-1 text-sm text-muted">
          Google does not allow Antigravity or Gemini CLI sign-ins in a proxy, so Gemini uses an API key from{" "}
          <a className="underline" href="https://aistudio.google.com/apikey" target="_blank" rel="noopener noreferrer">
            Google AI Studio
          </a>
          , billed per token. Use a project with billing on: Google may train on free-tier prompts. A Gemini subscription only works in Google&apos;s own apps.
        </p>
        <form onSubmit={(e) => void add(e)} className="mt-3 flex flex-col gap-2 sm:flex-row">
          <Input
            id="gemini-key"
            label="Gemini API key"
            type="password"
            placeholder="Gemini API key"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            required
            value={key}
            onChange={(e) => setKey(e.target.value)}
          />
          <Button type="submit" variant="primary" busy={busy}>
            Add
          </Button>
        </form>
        {error ? (
          <div className="mt-2">
            <ErrorNote>{error}</ErrorNote>
          </div>
        ) : null}
      </Card>
      <SectionTitle>Keys</SectionTitle>
      {hub.geminiKeys.length === 0 ? (
        <Empty title="No Gemini keys yet" />
      ) : (
        <div className="grid gap-3">
          {hub.geminiKeys.map((entry) => (
            <KeyRow key={entry.id} entry={entry} onError={setError} />
          ))}
        </div>
      )}
    </>
  );
}
