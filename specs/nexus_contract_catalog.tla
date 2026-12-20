---- MODULE nexus_contract_catalog ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Workers,    \* e.g. {"w1", "w2"}
    MaxWaves    \* e.g. 2 (upper bound on upstream verify/catalog waves)

KeyKinds == {"fw_nexus", "fpk_retired", "foreign"}
Origins == {"global_api", "us_api"}
Plans == {"PRO_AUTO", "ENT_OPEN"}

VARIABLES
    pc,                  \* [Workers -> {"idle", "verifying", "fetching", "done"}]
    inFlight,            \* BOOLEAN: single-flight gate per account
    holder,              \* Workers \cup {"none"}
    keyKind,             \* KeyKinds: retired fpk_ and foreign keys never hit upstream
    inferOrigin,         \* Origins: inference base URL (global or US residency)
    catalogOrigin,       \* {"none"} \cup Origins: catalog & plan reads must stay global_api
    pendingPlan,         \* {"UNKNOWN"} \cup Plans: in-flight verified plan before commit
    planTier,            \* {"UNKNOWN"} \cup Plans: atomically committed plan matching cache
    catalogKind,         \* {"empty", "auto_only", "full_open"}
    catalogGen,          \* 0..MaxWaves: monotonic generation of cached catalog
    upstreamHits,        \* 0..MaxWaves: total single-flight waves initiated
    autoExposed,         \* BOOLEAN: bare "auto" present in served catalog
    directModelAllowed   \* BOOLEAN: direct open model (e.g. deepseek-v4p1-flash-1214-ultrafast)

vars == <<pc, inFlight, holder, keyKind, inferOrigin, catalogOrigin, pendingPlan,
          planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

TypeOK ==
    /\ pc \in [Workers -> {"idle", "verifying", "fetching", "done"}]
    /\ inFlight \in BOOLEAN
    /\ holder \in Workers \cup {"none"}
    /\ keyKind \in KeyKinds
    /\ inferOrigin \in Origins
    /\ catalogOrigin \in {"none"} \cup Origins
    /\ pendingPlan \in {"UNKNOWN"} \cup Plans
    /\ planTier \in {"UNKNOWN"} \cup Plans
    /\ catalogKind \in {"empty", "auto_only", "full_open"}
    /\ catalogGen \in 0..MaxWaves
    /\ upstreamHits \in 0..MaxWaves
    /\ autoExposed \in BOOLEAN
    /\ directModelAllowed \in BOOLEAN

Init ==
    /\ pc = [w \in Workers |-> "idle"]
    /\ inFlight = FALSE
    /\ holder = "none"
    /\ keyKind \in KeyKinds
    /\ inferOrigin \in Origins
    /\ catalogOrigin = "none"
    /\ pendingPlan = "UNKNOWN"
    /\ planTier = "UNKNOWN"
    /\ catalogKind = "empty"
    /\ catalogGen = 0
    /\ upstreamHits = 0
    /\ autoExposed = FALSE
    /\ directModelAllowed = FALSE

\* Non-fw_ credentials (retired fpk_ or foreign keys like sk-ant-) fail closed locally
\* with zero upstream requests (matches nexus-cli fw_ gate).
RejectLocalKey(w) ==
    /\ pc[w] = "idle"
    /\ keyKind # "fw_nexus"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<inFlight, holder, keyKind, inferOrigin, catalogOrigin, pendingPlan,
                   planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

\* Start a single-flight verify+plan+catalog wave against global_api (never us_api).
StartWave(w) ==
    /\ pc[w] = "idle"
    /\ keyKind = "fw_nexus"
    /\ ~inFlight
    /\ upstreamHits < MaxWaves
    /\ inFlight' = TRUE
    /\ holder' = w
    /\ catalogOrigin' = "global_api"
    /\ pendingPlan' = "UNKNOWN"
    /\ upstreamHits' = upstreamHits + 1
    /\ pc' = [pc EXCEPT ![w] = "verifying"]
    /\ UNCHANGED <<keyKind, inferOrigin, planTier, catalogKind, catalogGen,
                   autoExposed, directModelAllowed>>

\* Concurrent caller joins active single-flight wave without hitting upstream.
CoalesceOnWave(w) ==
    /\ pc[w] = "idle"
    /\ keyKind = "fw_nexus"
    /\ inFlight
    /\ holder # w
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<inFlight, holder, keyKind, inferOrigin, catalogOrigin, pendingPlan,
                   planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

\* GET /verifyApiKey + GET /v1/accounts/{id}/nexusPlans resolves pending account tier.
\* Keep committed planTier untouched until the wave commits atomically.
FinishVerifyOk(w, p) ==
    /\ pc[w] = "verifying"
    /\ holder = w
    /\ p \in Plans
    /\ pendingPlan' = p
    /\ pc' = [pc EXCEPT ![w] = "fetching"]
    /\ UNCHANGED <<inFlight, holder, keyKind, inferOrigin, catalogOrigin,
                   planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

\* Plan lookup unavailable (5xx/timeout): fail closed; never promote/cache a full_open catalog.
FinishVerifyFail(w) ==
    /\ pc[w] = "verifying"
    /\ holder = w
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pendingPlan' = "UNKNOWN"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<keyKind, inferOrigin, catalogOrigin, planTier, catalogKind,
                   catalogGen, upstreamHits, autoExposed, directModelAllowed>>

\* GET /v1/serverless/models?use_cases=coding succeeds: atomically commit planTier and catalog.
FinishFetchOk(w) ==
    /\ pc[w] = "fetching"
    /\ holder = w
    /\ pendingPlan \in Plans
    /\ planTier' = pendingPlan
    /\ IF pendingPlan = "PRO_AUTO"
       THEN /\ catalogKind' = "auto_only"
            /\ autoExposed' = TRUE
            /\ directModelAllowed' = FALSE
       ELSE /\ catalogKind' = "full_open"
            /\ autoExposed' = TRUE
            /\ directModelAllowed' = TRUE
    /\ catalogGen' = IF catalogGen < MaxWaves THEN catalogGen + 1 ELSE catalogGen
    /\ pendingPlan' = "UNKNOWN"
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<keyKind, inferOrigin, catalogOrigin, upstreamHits>>

\* Catalog HTTP error or empty response never clobbers an already populated catalog;
\* if a downgrade to PRO_AUTO was confirmed, clamp the cached catalog to auto_only atomically.
FinishFetchEmptyOrError(w) ==
    /\ pc[w] = "fetching"
    /\ holder = w
    /\ IF pendingPlan = "PRO_AUTO" /\ catalogKind = "full_open"
       THEN /\ planTier' = "PRO_AUTO"
            /\ catalogKind' = "auto_only"
            /\ autoExposed' = TRUE
            /\ directModelAllowed' = FALSE
            /\ catalogGen' = IF catalogGen < MaxWaves THEN catalogGen + 1 ELSE catalogGen
       ELSE /\ UNCHANGED <<planTier, catalogKind, autoExposed, directModelAllowed, catalogGen>>
    /\ pendingPlan' = "UNKNOWN"
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<keyKind, inferOrigin, catalogOrigin, upstreamHits>>

\* After wave budget is exhausted, remaining idle valid-key workers complete via fallback/cache.
BoundedComplete(w) ==
    /\ pc[w] = "idle"
    /\ keyKind = "fw_nexus"
    /\ ~inFlight
    /\ upstreamHits >= MaxWaves
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<inFlight, holder, keyKind, inferOrigin, catalogOrigin, pendingPlan,
                   planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

\* Allow a second refresh wave (e.g. TTL expiry or downgrade check) within MaxWaves.
RetryWave(w) ==
    /\ pc[w] = "done"
    /\ keyKind = "fw_nexus"
    /\ ~inFlight
    /\ upstreamHits < MaxWaves
    /\ pc' = [pc EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<inFlight, holder, keyKind, inferOrigin, catalogOrigin, pendingPlan,
                   planTier, catalogKind, catalogGen, upstreamHits, autoExposed, directModelAllowed>>

Terminated ==
    /\ \A w \in Workers : pc[w] = "done"
    /\ UNCHANGED vars

Next ==
    \/ \E w \in Workers :
        \/ RejectLocalKey(w)
        \/ StartWave(w)
        \/ CoalesceOnWave(w)
        \/ \E p \in Plans : FinishVerifyOk(w, p)
        \/ FinishVerifyFail(w)
        \/ FinishFetchOk(w)
        \/ FinishFetchEmptyOrError(w)
        \/ BoundedComplete(w)
        \/ RetryWave(w)
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. Retired fpk_ or foreign keys never trigger upstream verify/catalog calls.
NoRetiredOrForeignKeySent ==
    (keyKind # "fw_nexus") => (upstreamHits = 0 /\ holder = "none" /\ catalogOrigin = "none")

\* 2. Catalog and plan lookups always hit global api.fireworks.ai, never us.api.fireworks.ai.
CatalogAlwaysGlobalOrigin ==
    catalogOrigin \in {"none", "global_api"}

\* 3. Direct open models (e.g. deepseek-v4p1-flash-1214-ultrafast) require committed ENT_OPEN.
PlanGatesDirectOpenModels ==
    directModelAllowed => (planTier = "ENT_OPEN" /\ catalogKind = "full_open")

\* 4. On committed PRO_AUTO, any populated catalog exposes bare "auto" and blocks direct open models.
AutoOnlyOnProTeam ==
    (planTier = "PRO_AUTO" /\ catalogKind # "empty") => (autoExposed /\ ~directModelAllowed)

\* 5. Unverified plan state never publishes or caches a full_open catalog.
NoUnverifiedFullCatalog ==
    (planTier = "UNKNOWN") => (catalogKind # "full_open" /\ ~directModelAllowed)

\* 6. At most one worker holds the single-flight verify/fetch gate per account.
SingleFlightMutualExclusion ==
    /\ Cardinality({w \in Workers : pc[w] \in {"verifying", "fetching"}}) <= 1
    /\ (inFlight <=> (holder # "none"))
    /\ (holder # "none" => pc[holder] \in {"verifying", "fetching"})

\* 7. Total upstream wave count stays strictly bounded by MaxWaves.
BoundedUpstreamWaves ==
    upstreamHits <= MaxWaves

\* --- TEMPORAL ACTION PROPERTIES ---

\* 8. Catalog generation never regresses.
MonotonicCatalogGen ==
    [][catalogGen' >= catalogGen]_vars

\* 9. Once populated with a live catalog, errors or empty payloads never clear it.
LiveCatalogSticky ==
    [][catalogKind # "empty" => catalogKind' # "empty"]_vars

\* 10. A confirmed PRO_AUTO downgrade during catalog failure never leaves direct open models enabled.
DowngradeAlwaysClamps ==
    [][(holder # "none" /\ pendingPlan = "PRO_AUTO" /\ pc[holder] = "fetching" /\ pc'[holder] = "done") => ~directModelAllowed']_vars

====
