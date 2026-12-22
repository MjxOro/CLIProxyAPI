package helps

import (
	"encoding/base64"
	"testing"

	"github.com/tidwall/gjson"
)

func testVertexBareTinkInteractionsSignature() string {
	payload := []byte{0x01, 0x8f, 0x3d, 0x6b, 0x5f}
	for len(payload) < 405 {
		payload = append(payload, byte(0xA0+len(payload)%0x20))
	}
	return base64.StdEncoding.EncodeToString(payload)
}

func TestSanitizeGeminiInteractionsUnsupportedInputIDs_ScopesVertexBareTink(t *testing.T) {
	sig := testVertexBareTinkInteractionsSignature()
	body := []byte(`{"input":[{"type":"user_input","content":[{"type":"text","text":"hi"}]},{"type":"thought","signature":"` + sig + `"}]}`)

	public := SanitizeGeminiInteractionsUnsupportedInputIDs(body, false)
	if gjson.GetBytes(public, `input.#(type=="thought")`).Exists() {
		t.Fatalf("public Interactions endpoint must drop the Vertex bare-Tink thought: %s", public)
	}

	vertex := SanitizeGeminiInteractionsUnsupportedInputIDs(body, true)
	if got := gjson.GetBytes(vertex, `input.#(type=="thought").signature`).String(); got != sig {
		t.Fatalf("Vertex Interactions endpoint must keep the bare-Tink signature, got %q", got)
	}
}

func TestSanitizeGeminiInteractionsSignsFirstUnsignedCallPerTurn(t *testing.T) {
	const bypass = "skip_thought_signature_validator"
	body := []byte(`{"input":[
		{"type":"user_input","content":[{"type":"text","text":"hi"}]},
		{"type":"thought","signature":"foreign!"},
		{"type":"function_call","id":"a","name":"read","arguments":{},"thought_signature":"foreign!"},
		{"type":"function_call","id":"b","name":"read","arguments":{},"signature":"foreign!"},
		{"type":"function_result","call_id":"a","result":"x"},
		{"type":"function_result","call_id":"b","result":"y"},
		{"type":"model_output","content":[{"type":"text","text":"next"}]},
		{"type":"function_call","id":"c","name":"read","arguments":{}},
		{"type":"function_result","call_id":"c","result":"z"}]}`)

	out := SanitizeGeminiInteractionsUnsupportedInputIDs(body, false)
	if gjson.GetBytes(out, `input.#(type=="thought")`).Exists() {
		t.Fatalf("foreign thought must be dropped: %s", out)
	}
	for id, want := range map[string]string{"a": bypass, "b": "", "c": bypass} {
		call := gjson.GetBytes(out, `input.#(id=="`+id+`")`)
		if got := call.Get("signature").String(); got != want {
			t.Errorf("call %s signature = %q, want %q", id, got, want)
		}
		if call.Get("thought_signature").Exists() {
			t.Errorf("call %s kept thought_signature alias", id)
		}
	}
}

func TestSanitizeGeminiInteractionsKeepsProviderSignatures(t *testing.T) {
	sig := testVertexBareTinkInteractionsSignature()
	thought := []byte(`{"input":[{"type":"thought","signature":"` + sig + `"},{"type":"function_call","id":"a","name":"read","arguments":{}}]}`)
	out := SanitizeGeminiInteractionsUnsupportedInputIDs(thought, true)
	if got := gjson.GetBytes(out, "input.0.signature").String(); got != sig {
		t.Fatalf("thought signature = %q, want original", got)
	}
	if gjson.GetBytes(out, "input.1.signature").Exists() {
		t.Fatalf("call after a signed thought must stay unsigned: %s", out)
	}

	call := []byte(`{"input":[{"type":"function_call","id":"a","name":"read","arguments":{},"signature":"` + sig + `"}]}`)
	out = SanitizeGeminiInteractionsUnsupportedInputIDs(call, true)
	if got := gjson.GetBytes(out, "input.0.signature").String(); got != sig {
		t.Fatalf("call signature = %q, want original", got)
	}
}
