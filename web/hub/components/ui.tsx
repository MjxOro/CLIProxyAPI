"use client";

import { Check, Copy, LoaderCircle, TriangleAlert } from "lucide-react";
import { useState, type AnchorHTMLAttributes, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode } from "react";
import type { Tone } from "@/lib/domain";

const cx = (...parts: Array<string | false | null | undefined>): string => parts.filter(Boolean).join(" ");

const TONE_TEXT: Record<Tone, string> = { ok: "text-ok", warn: "text-warn", bad: "text-bad", info: "text-info" };
const TONE_BG: Record<Tone, string> = { ok: "bg-ok", warn: "bg-warn", bad: "bg-bad", info: "bg-info" };
const TONE_SOFT: Record<Tone, string> = {
  ok: "bg-ok/12 text-ok",
  warn: "bg-warn/12 text-warn",
  bad: "bg-bad/12 text-bad",
  info: "bg-info/12 text-info",
};

type Variant = "primary" | "secondary" | "ghost" | "danger";
const VARIANT: Record<Variant, string> = {
  primary: "border-accent bg-accent text-accent-fg hover:brightness-110",
  secondary: "border-line-strong bg-surface text-fg hover:bg-surface-2",
  ghost: "border-transparent bg-transparent text-muted hover:bg-surface-2 hover:text-fg",
  danger: "border-transparent bg-transparent text-bad hover:bg-bad/10",
};
const BUTTON =
  "inline-flex min-h-9 items-center justify-center gap-1.5 rounded-md border px-3 text-[13px] font-medium transition-colors duration-150 disabled:hover:brightness-100";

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
        className={cx(
          "min-h-9 w-full min-w-0 rounded-md border border-line-strong bg-surface px-3 text-base text-fg placeholder:text-muted focus:border-accent sm:text-sm",
          className,
        )}
      />
    </>
  );
}

export function Card({ children, className, alert }: { readonly children: ReactNode; readonly className?: string; readonly alert?: boolean }) {
  return <div className={cx("rounded-lg border bg-surface p-4", alert ? "border-bad/60" : "border-line", className)}>{children}</div>;
}

/** Flat hairline panel for lists and tables. */
export function Panel({ children, className }: { readonly children: ReactNode; readonly className?: string }) {
  return <div className={cx("overflow-hidden rounded-lg border border-line bg-surface", className)}>{children}</div>;
}

export function StatusDot({ tone, label, className }: { readonly tone: Tone; readonly label?: string; readonly className?: string }) {
  return (
    <span className={cx("inline-flex items-center gap-1.5", className)}>
      <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", TONE_BG[tone])} />
      {label ? <span className={cx("text-xs font-medium", TONE_TEXT[tone])}>{label}</span> : null}
    </span>
  );
}

export function Pill({ tone, children }: { readonly tone: Tone; readonly children: ReactNode }) {
  return <span className={cx("inline-flex items-center whitespace-nowrap rounded px-1.5 py-0.5 text-[11px] font-semibold", TONE_SOFT[tone])}>{children}</span>;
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
      className="h-1 overflow-hidden rounded-full bg-bar"
    >
      <div className={cx("h-full rounded-full transition-[width] duration-300", TONE_BG[tone])} style={{ width: `${Math.max(0, Math.min(100, value))}%` }} />
    </div>
  );
}

/** Label above a mono value in a flat KPI strip. */
export function Metric({ label, value, sub, className }: { readonly label: string; readonly value: string; readonly sub?: string; readonly className?: string }) {
  return (
    <div className={cx("min-w-0 px-4 py-3", className)}>
      <div className="text-[11px] font-medium text-muted">{label}</div>
      <div className="tnum mt-0.5 truncate text-lg font-semibold text-fg">{value}</div>
      {sub ? <div className="truncate text-[11px] text-muted">{sub}</div> : null}
    </div>
  );
}

export function Stats({ items }: { readonly items: ReadonlyArray<readonly [string, string]> }) {
  return (
    <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-[13px] sm:grid-cols-[repeat(auto-fit,minmax(8.5rem,1fr))]">
      {items.map(([label, value]) => (
        <div key={label} className="min-w-0">
          <dt className="text-[11px] text-muted">{label}</dt>
          <dd className="tnum m-0 font-medium text-fg">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function PageHeading({ title, children, sub }: { readonly title: string; readonly children?: ReactNode; readonly sub?: string }) {
  return (
    <div className="mb-4 flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 className="text-xl font-semibold tracking-[-0.02em]">{title}</h1>
        {sub ? <p className="mt-0.5 text-[13px] text-muted">{sub}</p> : null}
      </div>
      {children}
    </div>
  );
}

export function SectionTitle({ children, action }: { readonly children: ReactNode; readonly action?: ReactNode }) {
  return (
    <div className="mb-2 mt-6 flex items-center justify-between gap-2">
      <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">{children}</h2>
      {action}
    </div>
  );
}

export function Empty({ title, children }: { readonly title: string; readonly children?: ReactNode }) {
  return (
    <div className="rounded-lg border border-dashed border-line-strong px-4 py-8 text-center">
      <p className="font-medium">{title}</p>
      {children ? <p className="mx-auto mt-1 max-w-prose text-[13px] text-muted">{children}</p> : null}
    </div>
  );
}

export function ErrorNote({ children }: { readonly children: ReactNode }) {
  return (
    <p role="alert" className="flex items-start gap-2 text-[13px] text-bad">
      <TriangleAlert aria-hidden className="mt-0.5 size-4 shrink-0" />
      <span className="min-w-0 break-words">{children}</span>
    </p>
  );
}

export function Skeleton({ className }: { readonly className?: string }) {
  return <div aria-hidden className={cx("animate-pulse rounded-lg bg-surface-2", className)} />;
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
    <pre className="tnum my-2 overflow-x-auto rounded-md border border-line bg-bg p-3 text-xs leading-relaxed text-fg">{children}</pre>
  );
}

export { cx };
