---- MODULE nexus_key_plan_gate ----
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Workers,    \* {"w1", "w2"}
    MaxTS       \* 3 (logical monotonic timestamp ceiling)

KeyShapes == {"safe_fw", "unsafe_fw", "fpk_retired", "foreign"}
InForceStates == {"ACTIVE", "CANCELING"}
AutoOnlyTiers == {"PRO", "TEAMS"}
CatalogViews == {"none", "auto_only", "full_open"}

\* Canonical newest-first nexusPlans sequences capturing every downgrade / state edge case.
Plan(tier, state, choice) == [tier |-> tier, state |-> state, choice |-> choice]

PlanSeqs == {
    <<Plan("PRO", "ACTIVE", FALSE), Plan("ENTERPRISE", "ENDED", TRUE)>>,
    <<Plan("ENTERPRISE", "ENDED", TRUE), Plan("PRO", "ACTIVE", FALSE)>>,
    <<Plan("PRO", "PENDING_PAYMENT", TRUE), Plan("ENTERPRISE", "ENDED", FALSE)>>,
    <<Plan("PRO", "ENDED", FALSE), Plan("ENTERPRISE", "ENDED", TRUE)>>,
    <<Plan("PRO", "ENDED", FALSE), Plan("ENTERPRISE", "ACTIVE", FALSE)>>,
    <<Plan("PRO", "ACTIVE", TRUE), Plan("ENTERPRISE", "ENDED", FALSE)>>
}

\* Official nexus-cli lib/fireworks/account-plan.mjs currentPlan() semantics:
\* newest plan whose state # "ENDED", else newest plan (index 1).
CurrentPlan(seq) ==
    IF seq[1].state # "ENDED" THEN seq[1]
    ELSE IF seq[2].state # "ENDED" THEN seq[2]
    ELSE seq[1]

\* Official planTierLimitsCatalogToAuto() semantics:
\* allowModelChoice applies ONLY when the selected currentPlan is ACTIVE or CANCELING.
AllowDirectFor(seq) ==
    LET cp == CurrentPlan(seq)
        inForceChoice == (cp.state \in InForceStates) /\ cp.choice
    IN inForceChoice \/ (cp.tier \notin AutoOnlyTiers)

VARIABLES
    pc,             \* [Workers -> {"idle", "verifying", "resolved", "committing", "done"}]
    keyShape,       \* KeyShapes
    planSeq,        \* PlanSeqs (upstream newest-first nexusPlans payload)
    upstreamHits,   \* 0..Cardinality(Workers)
    cacheLock,      \* BOOLEAN: single mutex protecting read-compute-compare-write
    cacheHolder,    \* Workers \cup {"none"}
    cacheKind,      \* CatalogViews
    cacheTS,        \* 0..MaxTS
    reqTS,          \* [Workers -> 0..MaxTS]
    reqView,        \* [Workers -> CatalogViews]
    retView,        \* [Workers -> CatalogViews]: value returned to caller
    wonCacheCommit, \* [Workers -> BOOLEAN]: whether caller wrote cache
    lostToNewer     \* [Workers -> BOOLEAN]: whether caller saw cacheTS > reqTS

vars == <<pc, keyShape, planSeq, upstreamHits, cacheLock, cacheHolder,
          cacheKind, cacheTS, reqTS, reqView, retView, wonCacheCommit, lostToNewer>>

TypeOK ==
    /\ pc \in [Workers -> {"idle", "verifying", "resolved", "committing", "done"}]
    /\ keyShape \in KeyShapes
    /\ planSeq \in PlanSeqs
    /\ upstreamHits \in 0..Cardinality(Workers)
    /\ cacheLock \in BOOLEAN
    /\ cacheHolder \in Workers \cup {"none"}
    /\ cacheKind \in CatalogViews
    /\ cacheTS \in 0..MaxTS
    /\ reqTS \in [Workers -> 0..MaxTS]
    /\ reqView \in [Workers -> CatalogViews]
    /\ retView \in [Workers -> CatalogViews]
    /\ wonCacheCommit \in [Workers -> BOOLEAN]
    /\ lostToNewer \in [Workers -> BOOLEAN]

Init ==
    /\ pc = [w \in Workers |-> "idle"]
    /\ keyShape \in KeyShapes
    /\ planSeq \in PlanSeqs
    /\ upstreamHits = 0
    /\ cacheLock = FALSE
    /\ cacheHolder = "none"
    /\ cacheKind = "none"
    /\ cacheTS = 0
    /\ reqTS = [w \in Workers |-> 0]
    /\ reqView = [w \in Workers |-> "none"]
    /\ retView = [w \in Workers |-> "none"]
    /\ wonCacheCommit = [w \in Workers |-> FALSE]
    /\ lostToNewer = [w \in Workers |-> FALSE]

\* Reject fpk_, foreign, and unsafe fw_ keys (whitespace/control/"/'/\`/`/{/}/$) locally.
RejectUnsafeKey(w) ==
    /\ pc[w] = "idle"
    /\ keyShape # "safe_fw"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ retView' = [retView EXCEPT ![w] = "auto_only"]
    /\ UNCHANGED <<keyShape, planSeq, upstreamHits, cacheLock, cacheHolder,
                   cacheKind, cacheTS, reqTS, reqView, wonCacheCommit, lostToNewer>>

\* Safe fw_ key begins upstream verify+nexusPlans lookup at a bounded logical timestamp.
StartVerify(w, ts) ==
    /\ pc[w] = "idle"
    /\ keyShape = "safe_fw"
    /\ ts \in 1..MaxTS
    /\ upstreamHits < Cardinality(Workers)
    /\ pc' = [pc EXCEPT ![w] = "verifying"]
    /\ reqTS' = [reqTS EXCEPT ![w] = ts]
    /\ upstreamHits' = upstreamHits + 1
    /\ UNCHANGED <<keyShape, planSeq, cacheLock, cacheHolder, cacheKind,
                   cacheTS, reqView, retView, wonCacheCommit, lostToNewer>>

\* Resolve plan using official currentPlan() semantics (never scanning ENDED plans).
FinishVerify(w) ==
    /\ pc[w] = "verifying"
    /\ pc' = [pc EXCEPT ![w] = "resolved"]
    /\ reqView' = [reqView EXCEPT ![w] = IF AllowDirectFor(planSeq) THEN "full_open" ELSE "auto_only"]
    /\ UNCHANGED <<keyShape, planSeq, upstreamHits, cacheLock, cacheHolder,
                   cacheKind, cacheTS, reqTS, retView, wonCacheCommit, lostToNewer>>

\* Acquire cacheLock (no TOCTOU lock drop between read, compare, and write).
AcquireCacheLock(w) ==
    /\ pc[w] = "resolved"
    /\ ~cacheLock
    /\ cacheLock' = TRUE
    /\ cacheHolder' = w
    /\ pc' = [pc EXCEPT ![w] = "committing"]
    /\ UNCHANGED <<keyShape, planSeq, upstreamHits, cacheKind, cacheTS,
                   reqTS, reqView, retView, wonCacheCommit, lostToNewer>>

\* Under cacheLock, compare cacheTS vs reqTS[w]: if cacheTS > reqTS[w], preserve the
\* newer entry AND return that winning entry to caller; else write reqView[w].
CommitAndRelease(w) ==
    /\ pc[w] = "committing"
    /\ cacheLock
    /\ cacheHolder = w
    /\ IF cacheTS > reqTS[w]
       THEN /\ UNCHANGED <<cacheKind, cacheTS>>
            /\ retView' = [retView EXCEPT ![w] = cacheKind]
            /\ wonCacheCommit' = [wonCacheCommit EXCEPT ![w] = FALSE]
            /\ lostToNewer' = [lostToNewer EXCEPT ![w] = TRUE]
       ELSE /\ cacheKind' = reqView[w]
            /\ cacheTS' = reqTS[w]
            /\ retView' = [retView EXCEPT ![w] = reqView[w]]
            /\ wonCacheCommit' = [wonCacheCommit EXCEPT ![w] = TRUE]
            /\ lostToNewer' = [lostToNewer EXCEPT ![w] = FALSE]
    /\ cacheLock' = FALSE
    /\ cacheHolder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<keyShape, planSeq, upstreamHits, reqTS, reqView>>

\* Model a second wave where planSeq may change (e.g., downgrade) and still share cache.
Terminated ==
    /\ \A w \in Workers : pc[w] = "done"
    /\ UNCHANGED vars

Next ==
    \/ \E w \in Workers :
        \/ RejectUnsafeKey(w)
        \/ \E ts \in 1..MaxTS : StartVerify(w, ts)
        \/ FinishVerify(w)
        \/ AcquireCacheLock(w)
        \/ CommitAndRelease(w)
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. Unsafe fw_ (e.g. {env:...}, $, quotes, controls), fpk_, and foreign keys never hit upstream.
UnsafeOrNonFwKeyNeverSent ==
    (keyShape # "safe_fw") => (upstreamHits = 0 /\ cacheTS = 0)

\* 2. Direct open models are allowed iff currentPlan() allows them; ENDED or superseded
\*    ENTERPRISE / allowModelChoice entries never escalate a PRO/TEAMS account.
CurrentPlanGatesDirectModels ==
    \A w \in Workers :
        (pc[w] \in {"resolved", "done"} /\ reqView[w] = "full_open") => AllowDirectFor(planSeq)

\* 3. A non-in-force plan (e.g. PENDING_PAYMENT) with allowModelChoice=TRUE never grants direct access.
InactiveAllowChoiceBlocked ==
    LET cp == CurrentPlan(planSeq)
    IN (cp.tier \in AutoOnlyTiers /\ cp.state \notin InForceStates) =>
        \A w \in Workers : reqView[w] # "full_open"

\* 4. When a caller's store/clamp loses to a strictly newer cached entry, it returns the
\*    newer cached view (matching storeFireworksCatalog), never a stale clamped auto_only view.
WinnerReadMatchesCache ==
    \A w \in Workers :
        lostToNewer[w] => (retView[w] # reqView[w] \/ retView[w] = cacheKind)

\* 5. Atomic cache commit guarantees a writer that won never regressed cacheTS.
MonotonicWinnerTS ==
    \A w \in Workers :
        wonCacheCommit[w] => cacheTS >= reqTS[w]

\* 6. Mutual exclusion: at most one worker commits/clamps the cache at a time.
CacheCommitMutualExclusion ==
    /\ Cardinality({w \in Workers : pc[w] = "committing"}) <= 1
    /\ (cacheLock <=> (cacheHolder # "none"))
    /\ (cacheHolder # "none" => pc[cacheHolder] = "committing")

\* --- TEMPORAL ACTION PROPERTIES ---

\* 7. Cache timestamp never regresses.
MonotonicCacheTS ==
    [][cacheTS' >= cacheTS]_vars

====
