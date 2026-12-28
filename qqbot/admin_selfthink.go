package qqbot

import (
	"encoding/json"
	"net/http"
)

// adminTriggerSelfThink reuses the real reflective queue; it does not reset tickers.
func (b *Bridge) adminTriggerSelfThink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if !b.cfg().SelfThinkEnabled {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "selfthink disabled"})
		return
	}
	b.mu.Lock()
	ready := b.loQ != nil
	b.mu.Unlock()
	if !ready {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "reflective worker not ready"})
		return
	}
	b.selfThinkOnce()
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "queued_or_coalesced"})
}
