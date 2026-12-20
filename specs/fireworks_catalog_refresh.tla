---- MODULE fireworks_catalog_refresh ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Workers,    \* e.g. {"w1", "w2"}
    MaxGen,     \* e.g. 2 (maximum live catalog generation)
    MaxWaves    \* e.g. 2 (maximum upstream refresh waves)

VARIABLES
    pc,               \* [Workers -> {"idle", "fetching", "done"}]
    inFlight,         \* BOOLEAN: single-flight guard per baseURL
    holder,           \* Workers \cup {"none"}
    cacheState,       \* "empty" | "populated"
    cacheGen,         \* 0..MaxGen (monotonic live catalog generation; 0 = empty/seed)
    cacheFresh,       \* BOOLEAN: whether cache entry is within TTL
    inFlightWaveGen,  \* [Workers -> 0..MaxGen]: generation snapshot when fetch began
    nextWaveGen,      \* 1..(MaxGen + 1): monotonic generator for live fetch waves
    upstreamHits,     \* 0..MaxWaves: total upstream GET /models requests issued
    servedSeed        \* [Workers -> BOOLEAN]: whether caller fell back to static seed

vars == <<pc, inFlight, holder, cacheState, cacheGen, cacheFresh,
          inFlightWaveGen, nextWaveGen, upstreamHits, servedSeed>>

TypeOK ==
    /\ pc \in [Workers -> {"idle", "fetching", "done"}]
    /\ inFlight \in BOOLEAN
    /\ holder \in Workers \cup {"none"}
    /\ cacheState \in {"empty", "populated"}
    /\ cacheGen \in 0..MaxGen
    /\ cacheFresh \in BOOLEAN
    /\ inFlightWaveGen \in [Workers -> 0..MaxGen]
    /\ nextWaveGen \in 1..(MaxGen + 1)
    /\ upstreamHits \in 0..MaxWaves
    /\ servedSeed \in [Workers -> BOOLEAN]

Init ==
    /\ pc = [w \in Workers |-> "idle"]
    /\ inFlight = FALSE
    /\ holder = "none"
    /\ cacheState = "empty"
    /\ cacheGen = 0
    /\ cacheFresh = FALSE
    /\ inFlightWaveGen = [w \in Workers |-> 0]
    /\ nextWaveGen = 1
    /\ upstreamHits = 0
    /\ servedSeed = [w \in Workers |-> FALSE]

\* Fast path: populated and fresh cache serves live catalog with zero upstream hits.
CacheHit(w) ==
    /\ pc[w] = "idle"
    /\ cacheState = "populated"
    /\ cacheFresh
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ servedSeed' = [servedSeed EXCEPT ![w] = FALSE]
    /\ UNCHANGED <<inFlight, holder, cacheState, cacheGen, cacheFresh,
                   inFlightWaveGen, nextWaveGen, upstreamHits>>

\* Cold or expired cache miss: acquire single-flight gate and start one upstream fetch.
StartFetch(w) ==
    /\ pc[w] = "idle"
    /\ (cacheState = "empty" \/ ~cacheFresh)
    /\ ~inFlight
    /\ nextWaveGen <= MaxGen
    /\ upstreamHits < MaxWaves
    /\ inFlight' = TRUE
    /\ holder' = w
    /\ pc' = [pc EXCEPT ![w] = "fetching"]
    /\ inFlightWaveGen' = [inFlightWaveGen EXCEPT ![w] = nextWaveGen]
    /\ nextWaveGen' = nextWaveGen + 1
    /\ upstreamHits' = upstreamHits + 1
    /\ servedSeed' = [servedSeed EXCEPT ![w] = FALSE]
    /\ UNCHANGED <<cacheState, cacheGen, cacheFresh>>

\* Concurrent caller during an active fetch coalesces onto the leader without hitting upstream.
CoalesceOnFetch(w) ==
    /\ pc[w] = "idle"
    /\ (cacheState = "empty" \/ ~cacheFresh)
    /\ inFlight
    /\ holder # w
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ servedSeed' = [servedSeed EXCEPT ![w] = (cacheState = "empty")]
    /\ UNCHANGED <<inFlight, holder, cacheState, cacheGen, cacheFresh,
                   inFlightWaveGen, nextWaveGen, upstreamHits>>

\* Upstream returns HTTP 200 with a non-empty valid catalog.
\* Generation guard prevents a slower response from overwriting a fresher entry.
FinishSuccess(w) ==
    /\ pc[w] = "fetching"
    /\ holder = w
    /\ cacheState' = "populated"
    /\ IF inFlightWaveGen[w] >= cacheGen
       THEN /\ cacheGen' = inFlightWaveGen[w]
            /\ cacheFresh' = TRUE
       ELSE /\ UNCHANGED <<cacheGen, cacheFresh>>
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ servedSeed' = [servedSeed EXCEPT ![w] = FALSE]
    /\ UNCHANGED <<inFlightWaveGen, nextWaveGen, upstreamHits>>

\* Upstream returns HTTP error, invalid JSON, or empty data[].
\* Never clobber an existing live catalog; on cold start serve static seed WITHOUT caching it.
FinishEmptyOrError(w) ==
    /\ pc[w] = "fetching"
    /\ holder = w
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ servedSeed' = [servedSeed EXCEPT ![w] = (cacheState = "empty")]
    /\ UNCHANGED <<cacheState, cacheGen, cacheFresh, inFlightWaveGen, nextWaveGen, upstreamHits>>

\* Deterministic TTL expiration (no wall-clock sleeps).
ExpireTTL ==
    /\ ~inFlight
    /\ cacheState = "populated"
    /\ cacheFresh
    /\ nextWaveGen <= MaxGen
    /\ upstreamHits < MaxWaves
    /\ cacheFresh' = FALSE
    /\ UNCHANGED <<pc, inFlight, holder, cacheState, cacheGen,
                   inFlightWaveGen, nextWaveGen, upstreamHits, servedSeed>>

\* Allow a completed worker to issue a subsequent request after expiry or seed fallback.
RetryAfterDone(w) ==
    /\ pc[w] = "done"
    /\ ~inFlight
    /\ (cacheState = "empty" \/ ~cacheFresh)
    /\ nextWaveGen <= MaxGen
    /\ upstreamHits < MaxWaves
    /\ pc' = [pc EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<inFlight, holder, cacheState, cacheGen, cacheFresh,
                   inFlightWaveGen, nextWaveGen, upstreamHits, servedSeed>>

\* When the bounded model-checking wave budget is exhausted, an idle caller returns
\* the cached live catalog (if populated) or the static seed fallback without exceeding MaxWaves.
BoundedFallback(w) ==
    /\ pc[w] = "idle"
    /\ (cacheState = "empty" \/ ~cacheFresh)
    /\ ~inFlight
    /\ (nextWaveGen > MaxGen \/ upstreamHits >= MaxWaves)
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ servedSeed' = [servedSeed EXCEPT ![w] = (cacheState = "empty")]
    /\ UNCHANGED <<inFlight, holder, cacheState, cacheGen, cacheFresh,
                   inFlightWaveGen, nextWaveGen, upstreamHits>>

Terminated ==
    /\ \A w \in Workers : pc[w] = "done"
    /\ UNCHANGED vars

Next ==
    \/ \E w \in Workers :
        \/ CacheHit(w)
        \/ StartFetch(w)
        \/ CoalesceOnFetch(w)
        \/ FinishSuccess(w)
        \/ FinishEmptyOrError(w)
        \/ RetryAfterDone(w)
        \/ BoundedFallback(w)
    \/ ExpireTTL
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. Single-flight mutual exclusion: at most one upstream GET /models active per baseURL.
MutualExclusionSingleFlight ==
    /\ Cardinality({w \in Workers : pc[w] = "fetching"}) <= 1
    /\ (inFlight <=> (holder # "none"))
    /\ (holder # "none" => pc[holder] = "fetching")

\* 2. Static seed fallback is never cached as a live TTL entry.
SeedNeverCachedAsLive ==
    (cacheState = "empty") => (cacheGen = 0 /\ ~cacheFresh)

\* 3. Populated cache always has a positive monotonic generation.
PopulatedHasPositiveGen ==
    (cacheState = "populated") => (cacheGen >= 1)

\* 4. Total upstream fetches stay strictly bounded by MaxWaves (no stampede).
BoundedFetchPerWave ==
    upstreamHits <= MaxWaves

\* --- TEMPORAL ACTION PROPERTIES ---

\* 5. Cache generation never regresses (no stale overwrite).
NoStaleOverwrite ==
    [][cacheGen' >= cacheGen]_vars

\* 6. Once populated with a live catalog, errors or empty payloads never clear it.
PopulatedSticky ==
    [][(cacheState = "populated") => (cacheState' = "populated")]_vars

====
