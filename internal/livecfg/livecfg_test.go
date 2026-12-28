package livecfg

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestHolderNewLoadStore(t *testing.T) {
	h := New(Snapshot{APIKey: "k1", SoftCooldown: time.Second, SanitizeFingerprints: true})
	if got := h.Load(); got.APIKey != "k1" || got.SoftCooldown != time.Second || !got.SanitizeFingerprints || got.RecordClientInfo {
		t.Fatalf("Load=%+v", got)
	}
	h.Store(Snapshot{APIKey: "k2", RecordClientInfo: true})
	if got := h.Load(); got.APIKey != "k2" || !got.RecordClientInfo || got.SanitizeFingerprints {
		t.Fatalf("Store 后 Load=%+v", got)
	}
}

func TestNilAndZeroHolderLoad(t *testing.T) {
	var h *Holder
	if got := h.Load(); got != (Snapshot{}) {
		t.Errorf("nil Holder 应返回零值快照: %+v", got)
	}
	var zero Holder
	if got := zero.Load(); got != (Snapshot{}) {
		t.Errorf("未 Store 的 Holder 应返回零值快照: %+v", got)
	}
}

func TestHolderConcurrentLoadStore(t *testing.T) {
	h := New(Snapshot{APIKey: "a"})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				h.Store(Snapshot{APIKey: fmt.Sprintf("k%d", i)})
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if s := h.Load(); s.APIKey == "" {
					t.Error("Load 不应看到空 APIKey（快照原子替换）")
					return
				}
			}
		}()
	}
	wg.Wait()
}
