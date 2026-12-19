"use client";

import { QueryClient, QueryClientProvider, useMutation, useQueryClient, type UseMutationResult } from "@tanstack/react-query";
import type * as Effect from "effect/Effect";
import * as Result from "effect/Result";
import { useState, type ReactNode } from "react";
import { run } from "./api/client";
import type { ApiError } from "./api/errors";

export const queryKeys = {
  hub: ["hub"] as const,
  agy: ["agy"] as const,
  agyLogin: ["agyLogin"] as const,
  history: (range: string) => ["history", range] as const,
};

/** Runs an Effect query and turns a typed ApiError failure into a rejection TanStack Query can surface. */
export async function apiQueryFn<A>(effect: Effect.Effect<A, ApiError>): Promise<A> {
  const result = await run(effect);
  if (!Result.isSuccess(result)) throw result.failure;
  return result.success;
}

export function QueryProvider({ children }: { readonly children: ReactNode }) {
  const [client] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: { retry: false },
        },
      }),
  );
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

/** Runs an Effect mutation and refreshes the hub snapshot after it succeeds. */
export function useHubMutation<TData, TVariables>(
  mutationFn: (variables: TVariables) => Effect.Effect<TData, ApiError>,
): UseMutationResult<TData, ApiError, TVariables, unknown> {
  const queryClient = useQueryClient();
  return useMutation<TData, ApiError, TVariables>({
    mutationFn: (variables) => apiQueryFn(mutationFn(variables)),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.hub }),
  });
}

/** Generic alias for mutations that do not necessarily affect the hub snapshot. */
export function useApiMutation<TData, TVariables>(
  mutationFn: (variables: TVariables) => Effect.Effect<TData, ApiError>,
): UseMutationResult<TData, ApiError, TVariables, unknown> {
  const queryClient = useQueryClient();
  return useMutation<TData, ApiError, TVariables>({
    mutationFn: (variables) => apiQueryFn(mutationFn(variables)),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.hub }),
  });
}
