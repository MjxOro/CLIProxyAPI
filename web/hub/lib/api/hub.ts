import * as Effect from "effect/Effect";
import * as Schema from "effect/Schema";
import { list, opt, request } from "./client";

export const ModelPricingSchema = Schema.Struct({
  input: opt(Schema.Number),
  output: opt(Schema.Number),
  cache_read: opt(Schema.Number),
  cache_write: opt(Schema.Number),
});
export type ModelPricing = Schema.Schema.Type<typeof ModelPricingSchema>;

export const ModelUsageSchema = Schema.Struct({
  model: Schema.String,
  requests: opt(Schema.Number),
  failures: opt(Schema.Number),
  input_tokens: opt(Schema.Number),
  output_tokens: opt(Schema.Number),
  cache_read_tokens: opt(Schema.Number),
  cache_write_tokens: opt(Schema.Number),
  pricing: opt(ModelPricingSchema),
});
export type ModelUsage = Schema.Schema.Type<typeof ModelUsageSchema>;

export const UsageSchema = Schema.Struct({
  requests: opt(Schema.Number),
  failures: opt(Schema.Number),
  input_tokens: opt(Schema.Number),
  output_tokens: opt(Schema.Number),
  cache_read_tokens: opt(Schema.Number),
  cache_write_tokens: opt(Schema.Number),
  last_request_at: opt(Schema.String),
  models: list(ModelUsageSchema),
});
export type Usage = Schema.Schema.Type<typeof UsageSchema>;

export const QuotaWindowSchema = Schema.Struct({
  name: Schema.String,
  used_percent: opt(Schema.Number),
  exhausted: opt(Schema.Boolean),
  resets_at: opt(Schema.String),
  weekly: opt(Schema.Boolean),
  label: opt(Schema.String),
});
export type QuotaWindow = Schema.Schema.Type<typeof QuotaWindowSchema>;

export const AccountSchema = Schema.Struct({
  id: Schema.String,
  auth_index: opt(Schema.String),
  name: opt(Schema.String),
  provider: Schema.String,
  health: Schema.String,
  health_detail: opt(Schema.String),
  email: opt(Schema.String),
  label: opt(Schema.String),
  account: opt(Schema.String),
  disabled: opt(Schema.Boolean),
  can_refresh: opt(Schema.Boolean),
  last_refresh: opt(Schema.String),
  next_retry_after: opt(Schema.String),
  access_token_expires_at: opt(Schema.String),
  quota_windows: list(QuotaWindowSchema),
  quota_observed_at: opt(Schema.String),
  quota_saved: opt(Schema.Boolean),
  quota_error: opt(Schema.String),
  token_usage: opt(UsageSchema),
  plan_name: opt(Schema.String),
  plan_price_usd: opt(Schema.Number),
});
export type Account = Schema.Schema.Type<typeof AccountSchema>;

export const MachineSchema = Schema.Struct({
  id: Schema.String,
  key: Schema.String,
  last_seen: opt(Schema.String),
  last_ip: opt(Schema.String),
  user_agent: opt(Schema.String),
  requests: opt(Schema.Number),
  usage: opt(UsageSchema),
});
export type Machine = Schema.Schema.Type<typeof MachineSchema>;

export const GeminiKeySchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
  auth_id: opt(Schema.String),
  token_usage: opt(UsageSchema),
});
export type GeminiKey = Schema.Schema.Type<typeof GeminiKeySchema>;

export const MetaKeySchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
  auth_id: opt(Schema.String),
  token_usage: opt(UsageSchema),
});
export type MetaKey = Schema.Schema.Type<typeof MetaKeySchema>;

export const VercelKeySchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
  auth_id: opt(Schema.String),
  token_usage: opt(UsageSchema),
});
export type VercelKey = Schema.Schema.Type<typeof VercelKeySchema>;

export const FireworksUsageSchema = Schema.Struct({
  period_start: opt(Schema.String),
  period_end: opt(Schema.String),
  monthly_used_percent: opt(Schema.Number),
  session_used_percent: opt(Schema.Number),
  overage_status: opt(Schema.String),
  suspend_state: opt(Schema.String),
  credit_standing: opt(Schema.String),
});
export type FireworksUsage = Schema.Schema.Type<typeof FireworksUsageSchema>;

export const FireworksSavingsSchema = Schema.Struct({
  start_date: opt(Schema.String),
  end_date: opt(Schema.String),
  actual_cost_usd: opt(Schema.Number),
  baseline_cost_usd: opt(Schema.Number),
  estimated_savings_usd: opt(Schema.Number),
  estimated_savings_fraction: opt(Schema.Number),
  cache_hit_rate_fraction: opt(Schema.Number),
  baseline_model: opt(Schema.String),
});
export type FireworksSavings = Schema.Schema.Type<typeof FireworksSavingsSchema>;

export const FireworksKeySchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
  auth_id: opt(Schema.String),
  token_usage: opt(UsageSchema),
  health: opt(Schema.String),
  health_detail: opt(Schema.String),
  plan_name: opt(Schema.String),
  plan_status: opt(Schema.String),
  plan_price_usd: opt(Schema.Number),
  usage: opt(FireworksUsageSchema),
  savings: opt(FireworksSavingsSchema),
  disabled: opt(Schema.Boolean),
});
export type FireworksKey = Schema.Schema.Type<typeof FireworksKeySchema>;

export const StencilKeySchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
  auth_id: opt(Schema.String),
  token_usage: opt(UsageSchema),
  health: opt(Schema.String),
  health_detail: opt(Schema.String),
  quota_windows: list(QuotaWindowSchema),
  quota_observed_at: opt(Schema.String),
  quota_error: opt(Schema.String),
  plan_name: opt(Schema.String),
  plan_status: opt(Schema.String),
  plan_exempt: opt(Schema.Boolean),
  plan_price_usd: opt(Schema.Number),
});
export type StencilKey = Schema.Schema.Type<typeof StencilKeySchema>;

export const CompatProviderSchema = Schema.Struct({
  id: Schema.String,
  name: Schema.String,
  base_url: opt(Schema.String),
  keys: opt(Schema.Number),
  auth_ids: list(Schema.String),
  token_usage: opt(UsageSchema),
});
export type CompatProvider = Schema.Schema.Type<typeof CompatProviderSchema>;

export const RejectedSchema = Schema.Struct({
  ip: Schema.String,
  attempts: opt(Schema.Number),
  last_seen: opt(Schema.String),
  user_agent: opt(Schema.String),
});
export type Rejected = Schema.Schema.Type<typeof RejectedSchema>;

const HubSchema = Schema.Struct({
  generated_at: opt(Schema.String),
  tracking_started_at: opt(Schema.String),
  accounts: list(AccountSchema),
  machines: list(MachineSchema),
  gemini_keys: list(GeminiKeySchema),
  meta_keys: list(MetaKeySchema),
  vercel_keys: list(VercelKeySchema),
  fireworks_keys: list(FireworksKeySchema),
  stencil_keys: list(StencilKeySchema),
  compat_providers: list(CompatProviderSchema),
  totals: opt(UsageSchema),
  rejected: list(RejectedSchema),
});

export interface Hub {
  readonly generatedAt: string | undefined;
  readonly trackingStartedAt: string | undefined;
  readonly accounts: ReadonlyArray<Account>;
  readonly machines: ReadonlyArray<Machine>;
  readonly geminiKeys: ReadonlyArray<GeminiKey>;
  readonly metaKeys: ReadonlyArray<MetaKey>;
  readonly vercelKeys: ReadonlyArray<VercelKey>;
  readonly fireworksKeys: ReadonlyArray<FireworksKey>;
  readonly stencilKeys: ReadonlyArray<StencilKey>;
  readonly compatProviders: ReadonlyArray<CompatProvider>;
  readonly totals: Usage | undefined;
  readonly rejected: ReadonlyArray<Rejected>;
}

export const fetchHub = request("GET", "/observability/hub", HubSchema).pipe(
  Effect.map(
    (hub): Hub => ({
      generatedAt: hub.generated_at ?? undefined,
      trackingStartedAt: hub.tracking_started_at ?? undefined,
      accounts: hub.accounts ?? [],
      machines: hub.machines ?? [],
      geminiKeys: hub.gemini_keys ?? [],
      metaKeys: hub.meta_keys ?? [],
      vercelKeys: hub.vercel_keys ?? [],
      fireworksKeys: hub.fireworks_keys ?? [],
      stencilKeys: hub.stencil_keys ?? [],
      compatProviders: hub.compat_providers ?? [],
      totals: hub.totals ?? undefined,
      rejected: hub.rejected ?? [],
    }),
  ),
);

/** Stores or clears a subscription's monthly fee (USD) used for plan-vs-API savings. */
export const setPlanPrice = (accountId: string, monthlyUsd: number | null) =>
  request(
    "PUT",
    "/observability/hub/plan-price",
    Schema.Struct({ account_id: Schema.String, monthly_usd: Schema.NullOr(Schema.Number) }),
    { account_id: accountId, monthly_usd: monthlyUsd },
  );

/** Clears a credential's cooldown and quota-exceeded state, e.g. after its usage was reset upstream. */
export const resetCooldown = (authIndex: string) =>
  request("POST", "/routing/cooldown/reset", Schema.Struct({ status: Schema.String }), { auth_index: authIndex });
