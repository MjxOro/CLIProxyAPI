---- MODULE google_ai_ultra_refresh ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Workers,        \* e.g. {"w1", "w2"}
    MaxTokenVer,    \* e.g. 2
    MaxNonce        \* e.g. 2

VARIABLES
    pc,               \* [Workers -> {"idle", "sending", "nonce_retry", "skew_retry", "done"}]
    inFlight,         \* BOOLEAN: single-flight guard per credential
    holder,           \* Workers \cup {"none"}
    authStatus,       \* "active" | "disabled_invalid_grant"
    tokenVersion,     \* 0..MaxTokenVer (monotonic access token generation)
    dpopNonce,        \* 0..MaxNonce (latest persisted DPoP-Nonce; 0 = unknown)
    serverNonce,      \* 1..MaxNonce (server's required DPoP-Nonce)
    clockSkewed,      \* BOOLEAN: whether client clock is skewed relative to server Date
    skewRetried,      \* [Workers -> BOOLEAN]: at most 1 clock-skew retry per refresh
    nonceRetried,     \* [Workers -> BOOLEAN]: at most 1 use_dpop_nonce retry per refresh
    nextJti,          \* Nat: monotonic generator for fresh refresh JTIs
    lastSentJti,      \* [Workers -> Nat]: JTI used in worker's current/last proof
    seenJtis,         \* SUBSET Nat: all JTIs ever transmitted
    jtiReused         \* BOOLEAN: latched TRUE if any proof ever reused a JTI

vars == <<pc, inFlight, holder, authStatus, tokenVersion, dpopNonce, serverNonce,
          clockSkewed, skewRetried, nonceRetried, nextJti, lastSentJti, seenJtis, jtiReused>>

ActivePCs == {"sending", "nonce_retry", "skew_retry"}

TypeOK ==
    /\ pc \in [Workers -> {"idle", "sending", "nonce_retry", "skew_retry", "done"}]
    /\ inFlight \in BOOLEAN
    /\ holder \in Workers \cup {"none"}
    /\ authStatus \in {"active", "disabled_invalid_grant"}
    /\ tokenVersion \in 0..MaxTokenVer
    /\ dpopNonce \in 0..MaxNonce
    /\ serverNonce \in 1..MaxNonce
    /\ clockSkewed \in BOOLEAN
    /\ skewRetried \in [Workers -> BOOLEAN]
    /\ nonceRetried \in [Workers -> BOOLEAN]
    /\ nextJti \in 1..12
    /\ lastSentJti \in [Workers -> 0..12]
    /\ jtiReused \in BOOLEAN

Init ==
    /\ pc = [w \in Workers |-> "idle"]
    /\ inFlight = FALSE
    /\ holder = "none"
    /\ authStatus = "active"
    /\ tokenVersion = 0
    /\ dpopNonce = 0
    /\ serverNonce = 1
    /\ clockSkewed \in {FALSE, TRUE}
    /\ skewRetried = [w \in Workers |-> FALSE]
    /\ nonceRetried = [w \in Workers |-> FALSE]
    /\ nextJti = 1
    /\ lastSentJti = [w \in Workers |-> 0]
    /\ seenJtis = {}
    /\ jtiReused = FALSE

\* Worker acquires the per-credential single-flight gate to refresh an active credential.
\* If the credential is already disabled_invalid_grant, no upstream call is made.
AcquireRefresh(w) ==
    /\ pc[w] = "idle"
    /\ IF authStatus = "disabled_invalid_grant"
       THEN /\ pc' = [pc EXCEPT ![w] = "done"]
            /\ UNCHANGED <<inFlight, holder, authStatus, tokenVersion, dpopNonce, serverNonce,
                           clockSkewed, skewRetried, nonceRetried, nextJti, lastSentJti, seenJtis, jtiReused>>
       ELSE /\ ~inFlight
            /\ tokenVersion < MaxTokenVer
            /\ nextJti < 12
            /\ inFlight' = TRUE
            /\ holder' = w
            /\ pc' = [pc EXCEPT ![w] = "sending"]
            /\ lastSentJti' = [lastSentJti EXCEPT ![w] = nextJti]
            /\ jtiReused' = (jtiReused \/ (nextJti \in seenJtis))
            /\ seenJtis' = seenJtis \cup {nextJti}
            /\ nextJti' = nextJti + 1
            /\ UNCHANGED <<authStatus, tokenVersion, dpopNonce, serverNonce, clockSkewed, skewRetried, nonceRetried>>

\* Coalesced waiter: when another worker already holds single-flight, a concurrent caller
\* waits until the flight finishes and observes the refreshed result without issuing a
\* duplicate upstream refresh.
CoalesceOnSuccess(w) ==
    /\ pc[w] = "idle"
    /\ ~inFlight
    /\ tokenVersion > 0
    /\ authStatus = "active"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<inFlight, holder, authStatus, tokenVersion, dpopNonce, serverNonce,
                   clockSkewed, skewRetried, nonceRetried, nextJti, lastSentJti, seenJtis, jtiReused>>

\* Upstream responds HTTP 400 use_dpop_nonce with a fresh DPoP-Nonce header.
\* Store the newer nonce and retry at most once with a fresh JTI.
HandleUseDPoPNonce(w) ==
    /\ pc[w] = "sending"
    /\ holder = w
    /\ dpopNonce < serverNonce
    /\ ~nonceRetried[w]
    /\ nextJti < 12
    /\ dpopNonce' = serverNonce
    /\ nonceRetried' = [nonceRetried EXCEPT ![w] = TRUE]
    /\ pc' = [pc EXCEPT ![w] = "nonce_retry"]
    /\ lastSentJti' = [lastSentJti EXCEPT ![w] = nextJti]
    /\ jtiReused' = (jtiReused \/ (nextJti \in seenJtis))
    /\ seenJtis' = seenJtis \cup {nextJti}
    /\ nextJti' = nextJti + 1
    /\ UNCHANGED <<inFlight, holder, authStatus, tokenVersion, serverNonce, clockSkewed, skewRetried>>

\* Upstream responds HTTP 400 invalid_dpop_proof with server Date header when clock is skewed.
\* Apply clock offset and retry at most once with a fresh JTI.
HandleClockSkew(w) ==
    /\ pc[w] \in {"sending", "nonce_retry"}
    /\ holder = w
    /\ clockSkewed
    /\ ~skewRetried[w]
    /\ nextJti < 12
    /\ clockSkewed' = FALSE
    /\ skewRetried' = [skewRetried EXCEPT ![w] = TRUE]
    /\ pc' = [pc EXCEPT ![w] = "skew_retry"]
    /\ lastSentJti' = [lastSentJti EXCEPT ![w] = nextJti]
    /\ jtiReused' = (jtiReused \/ (nextJti \in seenJtis))
    /\ seenJtis' = seenJtis \cup {nextJti}
    /\ nextJti' = nextJti + 1
    /\ UNCHANGED <<inFlight, holder, authStatus, tokenVersion, dpopNonce, serverNonce, nonceRetried>>

\* Upstream responds HTTP 200 with rotated access token (and optional rotated DPoP-Nonce).
HandleRefreshSuccess(w) ==
    /\ pc[w] \in ActivePCs
    /\ holder = w
    /\ dpopNonce = serverNonce
    /\ ~clockSkewed
    /\ tokenVersion < MaxTokenVer
    /\ tokenVersion' = tokenVersion + 1
    /\ dpopNonce' = IF serverNonce < MaxNonce THEN serverNonce ELSE dpopNonce
    /\ serverNonce' = IF serverNonce < MaxNonce THEN serverNonce + 1 ELSE serverNonce
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<authStatus, clockSkewed, skewRetried, nonceRetried, nextJti, lastSentJti, seenJtis, jtiReused>>

\* Upstream responds HTTP 400 invalid_grant or unauthorized_client -> terminal disable.
HandleDefinitiveInvalidGrant(w) ==
    /\ pc[w] \in ActivePCs
    /\ holder = w
    /\ authStatus' = "disabled_invalid_grant"
    /\ inFlight' = FALSE
    /\ holder' = "none"
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<tokenVersion, dpopNonce, serverNonce, clockSkewed, skewRetried, nonceRetried,
                   nextJti, lastSentJti, seenJtis, jtiReused>>

\* All workers finished (stuttering terminal state so TLC checks safety cleanly).
Terminated ==
    /\ \A w \in Workers : pc[w] = "done"
    /\ UNCHANGED vars

Next ==
    \/ \E w \in Workers :
        \/ AcquireRefresh(w)
        \/ CoalesceOnSuccess(w)
        \/ HandleUseDPoPNonce(w)
        \/ HandleClockSkew(w)
        \/ HandleRefreshSuccess(w)
        \/ HandleDefinitiveInvalidGrant(w)
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. Single-flight mutual exclusion: at most one upstream refresh is active per credential.
MutualExclusionSingleFlight ==
    /\ Cardinality({w \in Workers : pc[w] \in ActivePCs}) <= 1
    /\ (inFlight <=> (holder # "none"))
    /\ (holder # "none" => pc[holder] \in ActivePCs)

\* 2. Fresh JTI on every refresh and retry proof (RFC 9449).
NoJTIReuse == ~jtiReused

\* 3. Disabled invalid_grant credential never has an in-flight refresh.
NoRefreshWhenDisabled ==
    (authStatus = "disabled_invalid_grant") => (~inFlight /\ \A w \in Workers : pc[w] \notin ActivePCs)

\* 4. Stored DPoP nonce never exceeds server nonce and never regresses below 0.
NonceBounded ==
    dpopNonce <= serverNonce

\* --- TEMPORAL ACTION PROPERTIES (MONOTONICITY & STICKINESS) ---

MonotonicTokenAndNonce ==
    [][(tokenVersion' >= tokenVersion) /\ (dpopNonce' >= dpopNonce)]_vars

TerminalInvalidGrantSticky ==
    [][(authStatus = "disabled_invalid_grant") => (authStatus' = "disabled_invalid_grant")]_vars

====
