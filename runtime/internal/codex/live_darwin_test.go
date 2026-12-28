package codex

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TANDEM_CODEX_LIVE=check verifies isolation and login only.
// TANDEM_CODEX_LIVE=1 also consumes one ChatGPT subscription turn.
func TestSubscription(t *testing.T) {
	mode := os.Getenv("TANDEM_CODEX_LIVE")
	if mode != "1" && mode != "check" {
		t.Skip("set TANDEM_CODEX_LIVE=1 for a live subscription check")
	}
	c := Client{Project: t.TempDir(), State: t.TempDir(), Model: "gpt-6-astra"}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("isolated ChatGPT login verified")
	if mode == "check" {
		return
	}
	answer, events, err := c.Call(ctx, []byte("Return the JSON object with status equal to ok. Do not use tools."), []byte(`{"type":"object","properties":{"status":{"type":"string","enum":["ok"]}},"additionalProperties":false,"required":["status"]}`))
	if err != nil {
		t.Fatalf("%v, events=%d bytes", err, len(events))
	}
	var obj map[string]string
	if json.Unmarshal(answer, &obj) != nil || len(obj) != 1 || obj["status"] != "ok" {
		t.Fatal("unexpected synthetic response")
	}
	t.Logf("verified %d bytes of bound events", len(events))
}
