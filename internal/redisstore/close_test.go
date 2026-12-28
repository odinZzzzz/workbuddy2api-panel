package redisstore

import (
	"sync/atomic"
	"testing"
	"time"
)

// newBareUpstash 构造不触网络的 Upstash（client=nil），用于验证 goWrite/Close 语义。
func newBareUpstash(semCap int) *Upstash {
	return &Upstash{sem: make(chan struct{}, semCap), done: make(chan struct{})}
}

func TestUpstashCloseDrainsSubmittedWrites(t *testing.T) {
	u := newBareUpstash(1)
	var count atomic.Int32
	for i := 0; i < 5; i++ {
		u.goWrite(func() {
			time.Sleep(10 * time.Millisecond)
			count.Add(1)
		})
	}
	if err := u.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := count.Load(); got != 5 {
		t.Fatalf("Close 应等待全部已提交写完成，got %d/5", got)
	}
	// Close 后提交的写直接丢弃
	u.goWrite(func() { count.Add(1) })
	time.Sleep(30 * time.Millisecond)
	if got := count.Load(); got != 5 {
		t.Errorf("Close 后提交的写应被丢弃，got %d", got)
	}
}

func TestUpstashCloseIdempotent(t *testing.T) {
	u := newBareUpstash(1)
	if err := u.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := u.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestZeroValueUpstashClose(t *testing.T) {
	var u Upstash
	if err := u.Close(); err != nil {
		t.Fatalf("zero-value Close: %v", err)
	}
	u.goWrite(func() {}) // 关停后提交，直接丢弃，不 panic
}

func TestUpstashGoWriteRunsFn(t *testing.T) {
	u := newBareUpstash(1)
	done := make(chan struct{})
	u.goWrite(func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("goWrite 的 fn 未执行")
	}
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
}
