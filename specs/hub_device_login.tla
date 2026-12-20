---- MODULE hub_device_login ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Workers,    \* {"w1", "w2"} concurrent CLI pollers hitting /v1/auth/device/token
    Codes,      \* {"u1", "u2"} tiny user_code alphabet space to force collisions
    MaxCap      \* 2 maximum active (non-terminal) sessions in memory

ActiveStates == {"pending", "approved", "redeeming"}
TerminalStates == {"redeemed", "denied", "expired"}

VARIABLES
    state,              \* {"empty", "pending", "approved", "redeeming", "redeemed", "denied", "expired"}
    code,               \* {"none"} \cup Codes
    slot2State,         \* {"empty", "active"} (models sibling session for capacity & user_code collision)
    slot2Code,          \* {"none"} \cup Codes
    authApproved,       \* TRUE iff an authenticated management caller approved the session
    isExpired,          \* TRUE once monotonic clock reaches expiresAt
    nameTaken,          \* TRUE if approved machine name already exists in config.yaml
    claimant,           \* {"none"} \cup Workers holding atomic approved -> redeeming claim
    wState,             \* [Workers -> {"idle", "redeeming", "got_key", "failed"}]
    persistedCount,     \* 0..2 machine keys persisted to config.yaml for focal session
    returnedCount,      \* 0..2 machine keys returned over HTTP for focal session
    mintedAfterExpiry   \* TRUE if a key was ever claimed after expiry

vars == <<state, code, slot2State, slot2Code, authApproved, isExpired,
          nameTaken, claimant, wState, persistedCount, returnedCount,
          mintedAfterExpiry>>

ActiveCount ==
    (IF state \in ActiveStates THEN 1 ELSE 0) +
    (IF slot2State = "active" THEN 1 ELSE 0)

TypeOK ==
    /\ state \in {"empty"} \cup ActiveStates \cup TerminalStates
    /\ code \in {"none"} \cup Codes
    /\ slot2State \in {"empty", "active"}
    /\ slot2Code \in {"none"} \cup Codes
    /\ authApproved \in BOOLEAN
    /\ isExpired \in BOOLEAN
    /\ nameTaken \in BOOLEAN
    /\ claimant \in {"none"} \cup Workers
    /\ wState \in [Workers -> {"idle", "redeeming", "got_key", "failed"}]
    /\ persistedCount \in 0..2
    /\ returnedCount \in 0..2
    /\ mintedAfterExpiry \in BOOLEAN

Init ==
    /\ state = "empty"
    /\ code = "none"
    /\ slot2State = "empty"
    /\ slot2Code = "none"
    /\ authApproved = FALSE
    /\ isExpired = FALSE
    /\ nameTaken = FALSE
    /\ claimant = "none"
    /\ wState = [w \in Workers |-> "idle"]
    /\ persistedCount = 0
    /\ returnedCount = 0
    /\ mintedAfterExpiry = FALSE

\* Start sibling session (occupies 1 capacity slot and 1 user_code).
StartSibling(u) ==
    /\ slot2State = "empty"
    /\ ActiveCount < MaxCap
    /\ u \in Codes
    /\ (state \in ActiveStates => u # code)
    /\ slot2State' = "active"
    /\ slot2Code' = u
    /\ UNCHANGED <<state, code, authApproved, isExpired, nameTaken, claimant,
                   wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Expire/purge sibling session.
ClearSibling ==
    /\ slot2State = "active"
    /\ slot2State' = "empty"
    /\ slot2Code' = "none"
    /\ UNCHANGED <<state, code, authApproved, isExpired, nameTaken, claimant,
                   wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Start focal device session: enforces bounded capacity and retries on user_code collision.
StartFocal(u) ==
    /\ state = "empty"
    /\ ActiveCount < MaxCap
    /\ u \in Codes
    /\ (slot2State = "active" => u # slot2Code)
    /\ state' = "pending"
    /\ code' = u
    /\ authApproved' = FALSE
    /\ isExpired' = FALSE
    /\ UNCHANGED <<slot2State, slot2Code, nameTaken, claimant,
                   wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Clock crosses TTL boundary for focal session.
ExpireClock ==
    /\ state \in ActiveStates
    /\ ~isExpired
    /\ isExpired' = TRUE
    /\ IF state \in {"pending", "approved"}
       THEN state' = "expired"
       ELSE UNCHANGED state
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, nameTaken,
                   claimant, wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Authenticated management caller approves a non-expired pending session.
AuthApprove ==
    /\ state = "pending"
    /\ ~isExpired
    /\ state' = "approved"
    /\ authApproved' = TRUE
    /\ UNCHANGED <<code, slot2State, slot2Code, isExpired, nameTaken,
                   claimant, wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Authenticated management caller denies a non-expired pending session.
AuthDeny ==
    /\ state = "pending"
    /\ ~isExpired
    /\ state' = "denied"
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, isExpired, nameTaken,
                   claimant, wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Another admin concurrently creates the same machine name via POST /v8/management/access/machines.
ExternalCreateSameName ==
    /\ state \in {"pending", "approved", "redeeming"}
    /\ ~nameTaken
    /\ nameTaken' = TRUE
    /\ UNCHANGED <<state, code, slot2State, slot2Code, authApproved, isExpired,
                   claimant, wState, persistedCount, returnedCount, mintedAfterExpiry>>

\* Atomic CAS claim on POST /v1/auth/device/token: approved -> redeeming.
\* Only one worker can hold claimant; expired or unapproved sessions cannot be claimed.
ClaimRedeem(w) ==
    /\ wState[w] = "idle"
    /\ state = "approved"
    /\ authApproved
    /\ ~isExpired
    /\ claimant = "none"
    /\ state' = "redeeming"
    /\ claimant' = w
    /\ wState' = [wState EXCEPT ![w] = "redeeming"]
    /\ mintedAfterExpiry' = (mintedAfterExpiry \/ isExpired)
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, isExpired,
                   nameTaken, persistedCount, returnedCount>>

\* Losing concurrent poller observes non-approved state and returns without minting.
RejectRedeem(w) ==
    /\ wState[w] = "idle"
    /\ state \in {"pending", "redeeming", "redeemed", "denied", "expired"}
    /\ wState' = [wState EXCEPT ![w] = "failed"]
    /\ UNCHANGED <<state, code, slot2State, slot2Code, authApproved, isExpired,
                   nameTaken, claimant, persistedCount, returnedCount, mintedAfterExpiry>>

\* Claim winner checks config.yaml under h.mu and persists the minted key before responding.
CommitSuccess(w) ==
    /\ claimant = w
    /\ state = "redeeming"
    /\ wState[w] = "redeeming"
    /\ ~nameTaken
    /\ persistedCount' = persistedCount + 1
    /\ returnedCount' = returnedCount + 1
    /\ state' = "redeemed"
    /\ claimant' = "none"
    /\ wState' = [wState EXCEPT ![w] = "got_key"]
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, isExpired,
                   nameTaken, mintedAfterExpiry>>

\* Claim winner sees config save failure: rolls back h.cfg.APIKeys, returns no key.
\* Reverts to approved only if not expired; otherwise transitions to expired.
CommitPersistFail(w) ==
    /\ claimant = w
    /\ state = "redeeming"
    /\ wState[w] = "redeeming"
    /\ state' = IF isExpired THEN "expired" ELSE "approved"
    /\ claimant' = "none"
    /\ wState' = [wState EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, isExpired,
                   nameTaken, persistedCount, returnedCount, mintedAfterExpiry>>

\* Claim winner sees duplicate machine name under h.mu: refuses mint and marks session denied.
CommitNameConflict(w) ==
    /\ claimant = w
    /\ state = "redeeming"
    /\ wState[w] = "redeeming"
    /\ nameTaken
    /\ state' = "denied"
    /\ claimant' = "none"
    /\ wState' = [wState EXCEPT ![w] = "failed"]
    /\ UNCHANGED <<code, slot2State, slot2Code, authApproved, isExpired,
                   nameTaken, persistedCount, returnedCount, mintedAfterExpiry>>

Terminated ==
    /\ state \in TerminalStates
    /\ claimant = "none"
    /\ \A w \in Workers : wState[w] # "redeeming"
    /\ UNCHANGED vars

Next ==
    \/ \E u \in Codes : StartSibling(u)
    \/ ClearSibling
    \/ \E u \in Codes : StartFocal(u)
    \/ ExpireClock
    \/ AuthApprove
    \/ AuthDeny
    \/ ExternalCreateSameName
    \/ \E w \in Workers :
        \/ ClaimRedeem(w)
        \/ RejectRedeem(w)
        \/ CommitSuccess(w)
        \/ CommitPersistFail(w)
        \/ CommitNameConflict(w)
    \/ Terminated

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. No key can ever be persisted or returned without authenticated management approval.
NoUnauthenticatedMint ==
    (persistedCount > 0 \/ returnedCount > 0) => authApproved

\* 2. At most one machine key is ever persisted and returned per device_code (single-use).
SingleUseRedeem ==
    /\ persistedCount <= 1
    /\ returnedCount <= 1
    /\ Cardinality({w \in Workers : wState[w] = "got_key"}) <= 1

\* 3. Returned keys never exceed persisted keys (rollback-safe).
RedeemedImpliesPersisted ==
    returnedCount <= persistedCount

\* 4. No key claim occurs after TTL expiration.
NoMintAfterExpiry ==
    ~mintedAfterExpiry

\* 5. Mutual exclusion on the redeeming claim.
RedeemMutualExclusion ==
    /\ Cardinality({w \in Workers : wState[w] = "redeeming"}) <= 1
    /\ ((claimant # "none") <=> (state = "redeeming"))
    /\ (claimant # "none" => wState[claimant] = "redeeming")

\* 6. Bounded in-memory pending capacity.
BoundedCapacity ==
    ActiveCount <= MaxCap

\* 7. Active sessions never share a user_code.
UniqueActiveUserCodes ==
    (state \in ActiveStates /\ slot2State = "active") => (code # slot2Code)

\* 8. Name conflict never mints a duplicate or overwrites an existing key.
NoNameConflictMint ==
    (state = "redeemed") => ~nameTaken

\* --- TEMPORAL ACTION PROPERTIES ---

\* 9. Terminal states (redeemed, denied, expired) are absorbing (no replay or resurrection).
TerminalStatesAbsorbing ==
    [][(state \in TerminalStates) => (state' = state)]_vars

\* 10. Key counts are monotonically non-decreasing.
MonotonicMintCounts ==
    [][persistedCount' >= persistedCount /\ returnedCount' >= returnedCount]_vars

====
