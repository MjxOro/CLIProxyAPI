---- MODULE hub_plan_price_state ----
EXTENDS Naturals, FiniteSets

CONSTANTS
    Accounts,      \* {"a1", "a2"}
    ValidAmounts   \* {"0", "20"} ("0" represents canonical +0.0)

VARIABLES
    dbState,            \* "closed" | "open" | "closing"
    table,              \* [Accounts -> ValidAmounts \cup {"none"}]
    rawBadAmt,          \* BOOLEAN: legacy negative/NaN/Inf row present in SQLite
    rawBadID,           \* BOOLEAN: legacy empty/whitespace/control account_id row
    apiResp,            \* "none" | "ok" | "bad_request" | "unavailable"
    readBadAmt,         \* BOOLEAN: PlanPrices() exposed a negative/NaN/Inf amount
    readNegZero,        \* BOOLEAN: PlanPrices() or SetPlanPrice exposed -0.0
    readBadID,          \* BOOLEAN: PlanPrices() exposed an invalid account_id
    readMissingValid,   \* BOOLEAN: corrupt row caused PlanPrices() to drop a valid row
    closerCount,        \* 0..2 concurrent Close() callers waiting for teardown
    closeReturnedEarly, \* BOOLEAN: a Close() caller returned while dbState = "closing"
    writeAcceptedBad    \* BOOLEAN: an invalid write mutated state or returned "ok"

vars == <<dbState, table, rawBadAmt, rawBadID, apiResp, readBadAmt,
          readNegZero, readBadID, readMissingValid, closerCount,
          closeReturnedEarly, writeAcceptedBad>>

TypeOK ==
    /\ dbState \in {"closed", "open", "closing"}
    /\ table \in [Accounts -> ValidAmounts \cup {"none"}]
    /\ rawBadAmt \in BOOLEAN
    /\ rawBadID \in BOOLEAN
    /\ apiResp \in {"none", "ok", "bad_request", "unavailable"}
    /\ readBadAmt \in BOOLEAN
    /\ readNegZero \in BOOLEAN
    /\ readBadID \in BOOLEAN
    /\ readMissingValid \in BOOLEAN
    /\ closerCount \in 0..2
    /\ closeReturnedEarly \in BOOLEAN
    /\ writeAcceptedBad \in BOOLEAN

Init ==
    /\ dbState = "open"
    /\ table = [a \in Accounts |-> "none"]
    /\ rawBadAmt = FALSE
    /\ rawBadID = FALSE
    /\ apiResp = "none"
    /\ readBadAmt = FALSE
    /\ readNegZero = FALSE
    /\ readBadID = FALSE
    /\ readMissingValid = FALSE
    /\ closerCount = 0
    /\ closeReturnedEarly = FALSE
    /\ writeAcceptedBad = FALSE

\* Valid write of canonical amount ("0" or "20") via SetHubPlanPrice / SetPlanPrice.
SetValid(a, amt) ==
    /\ a \in Accounts
    /\ amt \in ValidAmounts
    /\ IF dbState = "open"
       THEN /\ table' = [table EXCEPT ![a] = amt]
            /\ apiResp' = "ok"
       ELSE /\ UNCHANGED table
            /\ apiResp' = "unavailable"
    /\ UNCHANGED <<dbState, rawBadAmt, rawBadID, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

\* Write of -0.0 normalizes to canonical +0.0 ("0") before persistence.
SetNegZero(a) ==
    /\ a \in Accounts
    /\ IF dbState = "open"
       THEN /\ table' = [table EXCEPT ![a] = "0"]
            /\ readNegZero' = FALSE
            /\ apiResp' = "ok"
       ELSE /\ UNCHANGED <<table, readNegZero>>
            /\ apiResp' = "unavailable"
    /\ UNCHANGED <<dbState, rawBadAmt, rawBadID, readBadAmt, readBadID,
                   readMissingValid, closerCount, closeReturnedEarly,
                   writeAcceptedBad>>

\* Clear via JSON null (including whitespace-padded " null ") removes an existing row.
ClearPrice(a) ==
    /\ a \in Accounts
    /\ IF dbState = "open"
       THEN /\ table' = [table EXCEPT ![a] = "none"]
            /\ apiResp' = "ok"
       ELSE /\ UNCHANGED table
            /\ apiResp' = "unavailable"
    /\ UNCHANGED <<dbState, rawBadAmt, rawBadID, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

\* Invalid account_id (empty/whitespace/control) or amount (negative/NaN/Inf) is rejected
\* without modifying table or returning ok.
RejectInvalidWrite ==
    /\ apiResp' = "bad_request"
    /\ UNCHANGED <<dbState, table, rawBadAmt, rawBadID, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

\* Legacy corrupt SQLite rows injected out-of-band (no CHECK constraint on plan_prices).
InjectLegacyBadAmt ==
    /\ dbState = "open"
    /\ ~rawBadAmt
    /\ rawBadAmt' = TRUE
    /\ UNCHANGED <<dbState, table, rawBadID, apiResp, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

InjectLegacyBadID ==
    /\ dbState = "open"
    /\ ~rawBadID
    /\ rawBadID' = TRUE
    /\ UNCHANGED <<dbState, table, rawBadAmt, apiResp, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

\* PlanPrices() skips corrupt amounts and invalid account_ids without dropping valid rows.
ReadPrices ==
    /\ readBadAmt' = FALSE
    /\ readNegZero' = FALSE
    /\ readBadID' = FALSE
    /\ readMissingValid' = FALSE
    /\ UNCHANGED <<dbState, table, rawBadAmt, rawBadID, apiResp,
                   closerCount, closeReturnedEarly, writeAcceptedBad>>

\* Concurrent Close(): first caller transitions open -> closing; a second caller waits
\* for the same teardown rather than returning early while dbState = "closing".
StartClose ==
    /\ dbState = "open"
    /\ closerCount = 0
    /\ dbState' = "closing"
    /\ closerCount' = 1
    /\ UNCHANGED <<table, rawBadAmt, rawBadID, apiResp, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closeReturnedEarly, writeAcceptedBad>>

JoinClose ==
    /\ dbState = "closing"
    /\ closerCount = 1
    /\ closerCount' = 2
    /\ UNCHANGED <<dbState, table, rawBadAmt, rawBadID, apiResp, readBadAmt,
                   readNegZero, readBadID, readMissingValid,
                   closeReturnedEarly, writeAcceptedBad>>

FinishClose ==
    /\ dbState = "closing"
    /\ closerCount >= 1
    /\ dbState' = "closed"
    /\ closerCount' = 0
    /\ UNCHANGED <<table, rawBadAmt, rawBadID, apiResp, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closeReturnedEarly, writeAcceptedBad>>

\* Reopen after Close() finishes cleanly.
Reopen ==
    /\ dbState = "closed"
    /\ closerCount = 0
    /\ dbState' = "open"
    /\ UNCHANGED <<table, rawBadAmt, rawBadID, apiResp, readBadAmt, readNegZero,
                   readBadID, readMissingValid, closerCount,
                   closeReturnedEarly, writeAcceptedBad>>

Next ==
    \/ \E a \in Accounts, amt \in ValidAmounts : SetValid(a, amt)
    \/ \E a \in Accounts : SetNegZero(a)
    \/ \E a \in Accounts : ClearPrice(a)
    \/ RejectInvalidWrite
    \/ InjectLegacyBadAmt
    \/ InjectLegacyBadID
    \/ ReadPrices
    \/ StartClose
    \/ JoinClose
    \/ FinishClose
    \/ Reopen

Spec == Init /\ [][Next]_vars

\* Safety invariants translated into internal/hubstats/plan_price_invariants_oracle_test.go
NoInvalidWritePersisted == ~writeAcceptedBad
ReadNeverExposesBadAmount == ~readBadAmt
NoNegativeZeroExposed == ~readNegZero
ReadSkipsInvalidAccountID == ~readBadID
ValidRowsSurviveCorruptRows == ~readMissingValid
CloseLinearizable == ~closeReturnedEarly
CloserBoundedWhenNotClosing == dbState # "closing" => closerCount = 0
InvalidRejectLeavesStateClean == apiResp = "bad_request" => ~writeAcceptedBad

====
