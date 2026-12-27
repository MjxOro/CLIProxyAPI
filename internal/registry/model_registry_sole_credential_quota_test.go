package registry

import (
	"testing"
	"time"
)

// A credential-wide 429 marks the model that received it "quota" and the credential's
// other models "credential_quota". With no other credential to serve them, all of them
// must stay listed like any quota cooldown instead of leaving only the model that
// received the 429 until a later request re-projects the credential.
func TestCredentialQuotaKeepsSoleCredentialModelsListed(t *testing.T) {
	r := newTestModelRegistry()
	models := []*ModelInfo{
		{ID: "claude-sonnet-5", OwnedBy: "anthropic", Type: "claude"},
		{ID: "claude-opus-5-5", OwnedBy: "anthropic", Type: "claude"},
		{ID: "claude-haiku-4-5", OwnedBy: "anthropic", Type: "claude"},
	}
	r.RegisterClient("claude-oauth", "claude", models)
	_, epoch := r.GetModelsAndEpochForClient("claude-oauth")
	if !r.ApplyClientModelProjections("claude-oauth", epoch, 1, []ClientModelProjection{
		{ModelID: "claude-sonnet-5", Suspended: true, SuspendReason: "quota", QuotaExceeded: true},
		{ModelID: "claude-opus-5-5", Suspended: true, SuspendReason: "credential_quota", QuotaExceeded: true},
		// A sibling without a recorded state of its own inherits the credential's suspension.
		{ModelID: "claude-haiku-4-5", Suspended: true, SuspendReason: "credential_quota"},
	}) {
		t.Fatal("failed to apply the credential-wide quota state")
	}
	if got := len(r.GetAvailableModels("claude")); got != len(models) {
		t.Errorf("/v1/models lists %d models during a credential-wide quota, want %d", got, len(models))
	}
	if got := len(r.GetAvailableModelsByProvider("claude")); got != len(models) {
		t.Errorf("provider catalog lists %d models during a credential-wide quota, want %d", got, len(models))
	}
	if got := len(r.GetAvailableModelInfos()); got != len(models) {
		t.Errorf("metadata catalog lists %d models during a credential-wide quota, want %d", got, len(models))
	}

	// After the quota window, the suspension alone still keeps each model listed.
	registration := r.models["claude-opus-5-5"]
	past := time.Now().Add(-2 * modelQuotaExceededWindow)
	registration.QuotaExceededClients["claude-oauth"] = &past
	if available, _ := modelRegistrationAvailability(registration, time.Now()); !available {
		t.Error("a credential-wide quota hid the model after the quota window")
	}
	if got := len(r.GetAvailableModelsByProvider("claude")); got != len(models) {
		t.Errorf("provider catalog lists %d models after the quota window, want %d", got, len(models))
	}

	// A suspension that is not a quota cooldown still hides the model.
	_, epoch = r.GetModelsAndEpochForClient("claude-oauth")
	if !r.ApplyClientModelProjections("claude-oauth", epoch, 2, []ClientModelProjection{
		{ModelID: "claude-opus-5-5", Suspended: true, SuspendReason: "unauthorized"},
	}) {
		t.Fatal("failed to apply the unauthorized state")
	}
	for _, model := range r.GetAvailableModelsByProvider("claude") {
		if model.ID == "claude-opus-5-5" {
			t.Error("a model whose only credential is unauthorized is still listed")
		}
	}

	// When a second credential is suspended for a non-quota reason, a sibling model
	// with only credential_quota (no active 5-minute quota timestamp) must also be hidden.
	r.RegisterClient("claude-api-backup", "claude", []*ModelInfo{
		{ID: "claude-haiku-4-5", OwnedBy: "anthropic", Type: "claude"},
	})
	_, backupEpoch := r.GetModelsAndEpochForClient("claude-api-backup")
	if !r.ApplyClientModelProjections("claude-api-backup", backupEpoch, 1, []ClientModelProjection{
		{ModelID: "claude-haiku-4-5", Suspended: true, SuspendReason: "manual"},
	}) {
		t.Fatal("failed to apply the manual suspension to backup client")
	}
	for _, model := range r.GetAvailableModelsByProvider("claude") {
		if model.ID == "claude-haiku-4-5" {
			t.Error("a model with one credential_quota client and one manual-suspended client is still listed in provider catalog")
		}
	}
	for _, model := range r.GetAvailableModels("claude") {
		if id, _ := model["id"].(string); id == "claude-haiku-4-5" {
			t.Error("a model with one credential_quota client and one manual-suspended client is still listed in /v1/models")
		}
	}
}

func TestPaymentRequiredKeepsSoleCredentialModelsListed(t *testing.T) {
	r := newTestModelRegistry()
	const modelID = "deepseek/deepseek-v4.1-flash-eco"
	r.RegisterClient("opengateway-key", "opengateway", []*ModelInfo{
		{ID: modelID, OwnedBy: "opengateway", Type: "openai-compatibility"},
	})
	_, epoch := r.GetModelsAndEpochForClient("opengateway-key")
	until := time.Now().Add(30 * time.Minute)
	if !r.ApplyClientModelProjections("opengateway-key", epoch, 1, []ClientModelProjection{
		{ModelID: modelID, Suspended: true, SuspendReason: "payment_required", SuspendedUntil: until},
	}) {
		t.Fatal("failed to apply payment_required projection")
	}

	if got := r.GetAvailableModels("openai"); len(got) != 1 || got[0]["id"] != modelID {
		t.Errorf("/v1/models hid sole payment_required model: got %v", got)
	}
	if got := r.GetAvailableModelsByProvider("opengateway"); len(got) != 1 || got[0].ID != modelID {
		t.Errorf("provider catalog hid sole payment_required model: got %v", got)
	}
	if got := r.GetAvailableModelInfos(); len(got) != 1 || got[0].ID != modelID {
		t.Errorf("metadata catalog hid sole payment_required model: got %v", got)
	}
	if got := r.GetModelCount(modelID); got != 0 {
		t.Errorf("GetModelCount during payment_required cooldown = %d, want 0", got)
	}
	if !r.IsModelSuspendedForClient("opengateway-key", modelID) {
		t.Error("IsModelSuspendedForClient = false during active payment_required cooldown, want true")
	}

	// Once SuspendedUntil passes, the timed suspension expires automatically.
	r.models[modelID].SuspendedUntil["opengateway-key"] = time.Now().Add(-time.Second)
	if got := r.GetModelCount(modelID); got != 1 {
		t.Errorf("GetModelCount after payment_required expiry = %d, want 1", got)
	}
	if r.IsModelSuspendedForClient("opengateway-key", modelID) {
		t.Error("IsModelSuspendedForClient = true after SuspendedUntil elapsed, want false")
	}

	// Paired with a non-quota manual suspension, the model stays hidden while payment_required is active.
	r.RegisterClient("opengateway-manual", "opengateway", []*ModelInfo{
		{ID: modelID, OwnedBy: "opengateway", Type: "openai-compatibility"},
	})
	_, epoch = r.GetModelsAndEpochForClient("opengateway-key")
	if !r.ApplyClientModelProjections("opengateway-key", epoch, 2, []ClientModelProjection{
		{ModelID: modelID, Suspended: true, SuspendReason: "payment_required", SuspendedUntil: until},
	}) {
		t.Fatal("failed to reapply active payment_required projection")
	}
	_, manualEpoch := r.GetModelsAndEpochForClient("opengateway-manual")
	if !r.ApplyClientModelProjections("opengateway-manual", manualEpoch, 1, []ClientModelProjection{
		{ModelID: modelID, Suspended: true, SuspendReason: "manual"},
	}) {
		t.Fatal("failed to apply manual suspension")
	}
	if got := r.GetAvailableModels("openai"); len(got) != 0 {
		t.Errorf("/v1/models listed model with payment_required + manual suspension: %v", got)
	}
}

func TestTimedNonQuotaSuspensionAutoExpiresInCatalogAndCache(t *testing.T) {
	r := newTestModelRegistry()
	const modelID = "deepseek/deepseek-v4.1-flash-ultrafast"
	r.RegisterClient("sole-client", "opengateway", []*ModelInfo{
		{ID: modelID, OwnedBy: "opengateway", Type: "openai-compatibility"},
	})
	_, epoch := r.GetModelsAndEpochForClient("sole-client")
	base := time.Now()
	until := base.Add(30 * time.Minute)
	if !r.ApplyClientModelProjections("sole-client", epoch, 1, []ClientModelProjection{
		{ModelID: modelID, Suspended: true, SuspendReason: "transient upstream error", SuspendedUntil: until},
	}) {
		t.Fatal("failed to apply timed non-quota suspension")
	}

	if got := r.GetAvailableModels("openai"); len(got) != 0 {
		t.Fatalf("/v1/models listed model during active non-quota suspension: %v", got)
	}
	if available, exp := modelRegistrationAvailability(r.models[modelID], base); available || !exp.Equal(until) {
		t.Fatalf("modelRegistrationAvailability(before expiry) = (%v, %v), want (false, %v)", available, exp, until)
	}
	if available, exp := modelRegistrationAvailability(r.models[modelID], until); !available || !exp.IsZero() {
		t.Fatalf("modelRegistrationAvailability(at expiry) = (%v, %v), want (true, zero)", available, exp)
	}

	// Simulate cache expiration at SuspendedUntil without another projection write.
	past := time.Now().Add(-time.Second)
	r.mutex.Lock()
	r.models[modelID].SuspendedUntil["sole-client"] = past
	r.availableModelsCache["openai"] = availableModelsCacheEntry{models: nil, expiresAt: past}
	r.mutex.Unlock()

	if got := r.GetAvailableModels("openai"); len(got) != 1 || got[0]["id"] != modelID {
		t.Errorf("/v1/models did not recover model after timed suspension expired: %v", got)
	}
	if got := r.GetAvailableModelsByProvider("opengateway"); len(got) != 1 || got[0].ID != modelID {
		t.Errorf("provider catalog did not recover model after timed suspension expired: %v", got)
	}
	if got := r.GetAvailableModelInfos(); len(got) != 1 || got[0].ID != modelID {
		t.Errorf("metadata catalog did not recover model after timed suspension expired: %v", got)
	}
	if got := r.GetModelCount(modelID); got != 1 {
		t.Errorf("GetModelCount after timed suspension expired = %d, want 1", got)
	}
}
