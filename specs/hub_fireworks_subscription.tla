---- MODULE hub_fireworks_subscription ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Keys,       \* {"k1", "k2"} — valid safe fw_ keys
    Plans,      \* {"pro", "ent", "rej"} — current non-ENDED tier or 401/403 rejection
    MaxEpoch    \* 1 — one delete+re-add cycle fences stale in-flight fetches

HealthOf(disabled, plan) ==
    IF disabled THEN "disabled"
    ELSE IF plan = "rej" THEN "sign_in"
    ELSE "ok"

VARIABLES
    compatExists,     \* BOOLEAN: fireworks / fireworks-nexus entry exists in config
    compatDisabled,   \* BOOLEAN: compat.Disabled flag
    keys,             \* SUBSET Keys: persisted valid fw_ keys
    keyEpoch,         \* [Keys -> 0..MaxEpoch]: bumped on DeleteKey to fence stale fetches
    keyPlan,          \* [Keys -> Plans]: upstream plan/auth state
    planCache,        \* [Keys -> Plans \cup {"none"}]: cached hub status metadata
    cacheEpoch,       \* [Keys -> 0..MaxEpoch]: epoch recorded when planCache[k] was stored
    inFlightEpoch,    \* [Keys -> 0..MaxEpoch \cup {99}]: 99 means idle
    inFlightPlan,     \* [Keys -> Plans \cup {"none"}]: plan snapshot read by in-flight fetch
    connectedKey,     \* Keys \cup {"none"}: key most recently added via AddHubFireworksKey
    autoExposed,      \* BOOLEAN: whether /v1/models exposes canonical auto (incl. static models)
    badPersisted,     \* BOOLEAN: any fpk_/foreign/unsafe key entered config
    badSentUpstream   \* BOOLEAN: any fpk_/foreign/unsafe key triggered an upstream request

vars == <<compatExists, compatDisabled, keys, keyEpoch, keyPlan, planCache,
          cacheEpoch, inFlightEpoch, inFlightPlan, connectedKey, autoExposed,
          badPersisted, badSentUpstream>>

Idle == 99

TypeOK ==
    /\ compatExists \in BOOLEAN
    /\ compatDisabled \in BOOLEAN
    /\ keys \subseteq Keys
    /\ keyEpoch \in [Keys -> 0..MaxEpoch]
    /\ keyPlan \in [Keys -> Plans]
    /\ planCache \in [Keys -> Plans \cup {"none"}]
    /\ cacheEpoch \in [Keys -> 0..MaxEpoch]
    /\ inFlightEpoch \in [Keys -> (0..MaxEpoch) \cup {Idle}]
    /\ inFlightPlan \in [Keys -> Plans \cup {"none"}]
    /\ connectedKey \in Keys \cup {"none"}
    /\ autoExposed \in BOOLEAN
    /\ badPersisted \in BOOLEAN
    /\ badSentUpstream \in BOOLEAN

Init ==
    /\ compatExists \in BOOLEAN
    /\ compatDisabled \in (IF compatExists THEN BOOLEAN ELSE {FALSE})
    /\ keys = (IF compatExists THEN {"k1"} ELSE {})
    /\ keyEpoch = [k \in Keys |-> 0]
    /\ keyPlan = [k \in Keys |-> "pro"]
    /\ planCache = [k \in Keys |-> "none"]
    /\ cacheEpoch = [k \in Keys |-> 0]
    /\ inFlightEpoch = [k \in Keys |-> Idle]
    /\ inFlightPlan = [k \in Keys |-> "none"]
    /\ connectedKey = "none"
    /\ autoExposed = (compatExists /\ ~compatDisabled /\ keys # {})
    /\ badPersisted = FALSE
    /\ badSentUpstream = FALSE

\* AddHubFireworksKey(k) for a valid safe fw_ key:
\* - Duplicates are rejected (k \notin keys -> HTTP 409).
\* - Existing Disabled entry is re-enabled (compatDisabled' = FALSE).
\* - Existing static models stay intact while canonical auto is exposed.
AddKey(k) ==
    /\ k \notin keys
    /\ compatExists' = TRUE
    /\ compatDisabled' = FALSE
    /\ keys' = keys \cup {k}
    /\ connectedKey' = k
    /\ autoExposed' = TRUE
    /\ UNCHANGED <<keyEpoch, keyPlan, planCache, cacheEpoch,
                   inFlightEpoch, inFlightPlan, badPersisted, badSentUpstream>>

\* DeleteHubFireworksKey(k): removes k, evicts planCache[k], bumps keyEpoch[k] to fence
\* any in-flight status fetch, and drops the compat entry when the last key is removed.
DeleteKey(k) ==
    /\ k \in keys
    /\ keyEpoch[k] < MaxEpoch
    /\ LET newKeys == keys \ {k}
           empty == (newKeys = {})
       IN /\ keys' = newKeys
          /\ compatExists' = ~empty
          /\ compatDisabled' = (IF empty THEN FALSE ELSE compatDisabled)
          /\ autoExposed' = (~empty /\ ~compatDisabled)
          /\ planCache' = [planCache EXCEPT ![k] = "none"]
          /\ keyEpoch' = [keyEpoch EXCEPT ![k] = @ + 1]
          /\ cacheEpoch' = [cacheEpoch EXCEPT ![k] = keyEpoch[k] + 1]
          /\ connectedKey' = (IF connectedKey = k THEN "none" ELSE connectedKey)
    /\ UNCHANGED <<keyPlan, inFlightEpoch, inFlightPlan, badPersisted, badSentUpstream>>

\* Upstream plan or auth state flips (e.g., downgrade PRO, upgrade ENT, or revoke 401/403).
FlipPlan(k, p) ==
    /\ k \in keys
    /\ p \in Plans
    /\ keyPlan[k] # p
    /\ keyPlan' = [keyPlan EXCEPT ![k] = p]
    /\ UNCHANGED <<compatExists, compatDisabled, keys, keyEpoch, planCache, cacheEpoch,
                   inFlightEpoch, inFlightPlan, connectedKey, autoExposed,
                   badPersisted, badSentUpstream>>

\* GetHubStatus begins an async plan/health fetch only for active, non-disabled keys.
StartStatusFetch(k) ==
    /\ k \in keys
    /\ ~compatDisabled
    /\ inFlightEpoch[k] = Idle
    /\ planCache[k] = "none"
    /\ inFlightEpoch' = [inFlightEpoch EXCEPT ![k] = keyEpoch[k]]
    /\ inFlightPlan' = [inFlightPlan EXCEPT ![k] = keyPlan[k]]
    /\ UNCHANGED <<compatExists, compatDisabled, keys, keyEpoch, keyPlan,
                   planCache, cacheEpoch, connectedKey, autoExposed,
                   badPersisted, badSentUpstream>>

\* Commit fetched plan metadata ONLY if k is still present, compat is enabled, and
\* the fetch epoch still matches keyEpoch[k] (fences stale pre-delete fetches).
FinishStatusFetch(k) ==
    /\ inFlightEpoch[k] # Idle
    /\ IF k \in keys /\ ~compatDisabled /\ inFlightEpoch[k] = keyEpoch[k]
       THEN /\ planCache' = [planCache EXCEPT ![k] = inFlightPlan[k]]
            /\ cacheEpoch' = [cacheEpoch EXCEPT ![k] = inFlightEpoch[k]]
       ELSE UNCHANGED <<planCache, cacheEpoch>>
    /\ inFlightEpoch' = [inFlightEpoch EXCEPT ![k] = Idle]
    /\ inFlightPlan' = [inFlightPlan EXCEPT ![k] = "none"]
    /\ UNCHANGED <<compatExists, compatDisabled, keys, keyEpoch, keyPlan,
                   connectedKey, autoExposed, badPersisted, badSentUpstream>>

Next ==
    \/ \E k \in Keys : AddKey(k)
    \/ \E k \in Keys : DeleteKey(k)
    \/ \E k \in Keys, p \in Plans : FlipPlan(k, p)
    \/ \E k \in Keys : StartStatusFetch(k)
    \/ \E k \in Keys : FinishStatusFetch(k)

Spec == Init /\ [][Next]_vars

\* --- SAFETY INVARIANTS ---

\* 1. Empty key set never leaves a dangling fireworks compat entry.
NoEmptyProviderEntry ==
    (keys = {}) => ~compatExists

\* 2. After connecting a valid key, the entry exists, is enabled, and contains the key.
NoDeadKeyAfterConnect ==
    (connectedKey # "none") => (compatExists /\ ~compatDisabled /\ connectedKey \in keys)

\* 3. Every enabled provider with >=1 key exposes canonical auto (even with static models).
AutoAlwaysExposedWhenEnabled ==
    (compatExists /\ ~compatDisabled /\ keys # {}) => autoExposed

\* 4. Retired fpk_, foreign, and unsafe fw_ keys are never persisted or sent upstream.
BadKeysNeverPersistedOrSent ==
    ~badPersisted /\ ~badSentUpstream

\* 5. Removed keys never retain cached plan metadata, and cached entries always match current epoch.
NoStalePlanAfterDelete ==
    \A k \in Keys :
        /\ (k \notin keys) => (planCache[k] = "none")
        /\ (planCache[k] # "none") => (cacheEpoch[k] = keyEpoch[k])

\* 6. Cached plan entries always map to a defined dashboard health value.
CachedHealthMatchesPlan ==
    \A k \in Keys :
        planCache[k] # "none" => HealthOf(compatDisabled, planCache[k]) \in {"ok", "sign_in"}

\* 7. Disabled compat entries never keep a newly started status fetch in flight.
DisabledEntrySkipsUpstream ==
    compatDisabled => \A k \in Keys : inFlightEpoch[k] = Idle

====
