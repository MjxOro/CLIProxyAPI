"use client";

import { Check, Copy, LoaderCircle, TriangleAlert } from "lucide-react";
import { useState, type AnchorHTMLAttributes, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode } from "react";
import type { Tone } from "@/lib/domain";

const cx = (...parts: Array<string | false | null | undefined>): string => parts.filter(Boolean).join(" ");

const TONE_TEXT: Record<Tone, string> = { ok: "text-ok", warn: "text-warn", bad: "text-bad", info: "text-info" };
const TONE_BG: Record<Tone, string> = { ok: "bg-ok", warn: "bg-warn", bad: "bg-bad", info: "bg-info" };

type Variant = "primary" | "secondary" | "danger";
const VARIANT: Record<Variant, string> = {
  primary: "border-accent bg-accent text-accent-fg hover:brightness-110",
  secondary: "border-line bg-surface text-fg hover:bg-surface-2",
  danger: "border-line bg-surface text-bad hover:bg-surface-2",
};
const BUTTON = "inline-flex min-h-11 items-center justify-center gap-2 rounded-lg border px-4 text-sm font-semibold transition-colors duration-200 disabled:hover:brightness-100";

export function Button({
  variant = "secondary",
  busy,
  className,
  children,
  ...rest
}: ButtonHTMLAttributes<HTMLButtonElement> & { readonly variant?: Variant; readonly busy?: boolean }) {
  return (
    <button type="button" {...rest} disabled={rest.disabled || busy} className={cx(BUTTON, VARIANT[variant], className)}>
      {busy ? <LoaderCircle aria-hidden className="size-4 animate-spin" /> : null}
      {children}
    </button>
  );
}

export function LinkButton({
  variant = "secondary",
  className,
  ...rest
}: AnchorHTMLAttributes<HTMLAnchorElement> & { readonly variant?: Variant }) {
  return <a {...rest} className={cx(BUTTON, VARIANT[variant], className)} />;
}

export function Input({ label, className, id, ...rest }: InputHTMLAttributes<HTMLInputElement> & { readonly label: string }) {
  return (
    <>
      <label htmlFor={id} className="sr-only">
        {label}
      </label>
      <input
        id={id}
        {...rest}
        className={cx("min-h-11 w-full min-w-0 rounded-lg border border-line bg-surface px-3 text-base text-fg placeholder:text-muted", className)}
      />
    </>
  );
}

export function Card({ children, className, alert }: { readonly children: ReactNode; readonly className?: string; readonly alert?: boolean }) {
  return <div className={cx("rounded-xl border bg-surface p-4", alert ? "border-bad" : "border-line", className)}>{children}</div>;
}

export function Pill({ tone, children }: { readonly tone: Tone; readonly children: ReactNode }) {
  return (
    <span className={cx("inline-flex items-center whitespace-nowrap rounded-full border border-current px-2.5 py-0.5 text-xs font-semibold", TONE_TEXT[tone])}>
      {children}
    </span>
  );
}

export const toneText = (tone: Tone): string => TONE_TEXT[tone];

export function Meter({ value, tone, label }: { readonly value: number; readonly tone: Tone; readonly label: string }) {
  return (
    <div
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(value)}
      className="h-2 overflow-hidden rounded bg-bar"
    >
      <div className={cx("h-full rounded transition-[width] duration-300", TONE_BG[tone])} style={{ width: `${Math.max(0, Math.min(100, value))}%` }} />
    </div>
  );
}

export function Stats({ items }: { readonly items: ReadonlyArray<readonly [string, string]> }) {
  return (
    <dl className="grid grid-cols-[repeat(auto-fit,minmax(8.5rem,1fr))] gap-x-4 gap-y-2 text-sm">
      {items.map(([label, value]) => (
        <div key={label} className="min-w-0">
          <dt className="text-muted">{label}</dt>
          <dd className="m-0 font-semibold tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function PageHeading({ title, children }: { readonly title: string; readonly children?: ReactNode }) {
  return (
    <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
      <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
      {children}
    </div>
  );
}

export function SectionTitle({ children }: { readonly children: ReactNode }) {
  return <h2 className="mb-2 mt-6 text-xs font-semibold uppercase tracking-wider text-muted">{children}</h2>;
}

export function Empty({ title, children }: { readonly title: string; readonly children?: ReactNode }) {
  return (
    <Card className="text-center">
      <p className="font-semibold">{title}</p>
      {children ? <p className="mx-auto mt-1 max-w-prose text-sm text-muted">{children}</p> : null}
    </Card>
  );
}

export function ErrorNote({ children }: { readonly children: ReactNode }) {
  return (
    <p role="alert" className="flex items-start gap-2 text-sm text-bad">
      <TriangleAlert aria-hidden className="mt-0.5 size-4 shrink-0" />
      <span className="min-w-0 break-words">{children}</span>
    </p>
  );
}

export function Skeleton({ className }: { readonly className?: string }) {
  return <div aria-hidden className={cx("animate-pulse rounded-xl bg-surface-2", className)} />;
}

export function CopyButton({ text, label = "Copy" }: { readonly text: string; readonly label?: string }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle");
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setState("copied");
    } catch {
      setState("failed");
    }
  };
  return (
    <Button onClick={() => void copy()}>
      {state === "copied" ? <Check aria-hidden className="size-4" /> : <Copy aria-hidden className="size-4" />}
      <span role="status">{state === "copied" ? "Copied" : state === "failed" ? "Select and copy manually" : label}</span>
    </Button>
  );
}

export function Code({ children }: { readonly children: string }) {
  return (
    <pre className="my-1.5 overflow-x-auto rounded-lg border border-line bg-bg p-3 font-mono text-xs leading-relaxed text-fg">{children}</pre>
  );
}

export { cx };
