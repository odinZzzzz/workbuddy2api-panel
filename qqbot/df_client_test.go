package qqbot

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type dfRTFunc func(*http.Request) (*http.Response, error)

func (f dfRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDFClientNewsCacheAndFallback(t *testing.T) {
	const body = `{"status":0,"data":{"items":[{"sTitle":"标题","sCreated":"2026-12-28 10:00:00","iDocID":"1"}]}}`
	calls := 0
	fail := false
	d := &dfClient{http: &http.Client{Transport: dfRTFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if fail {
			return nil, errors.New("boom")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}}

	l1, err := d.News(time.Hour)
	if err != nil || len(l1) != 1 || calls != 1 {
		t.Fatalf("首次 News: len=%d err=%v calls=%d", len(l1), err, calls)
	}
	// TTL 内命中缓存，不再请求
	if _, err := d.News(time.Hour); err != nil || calls != 1 {
		t.Errorf("TTL 内应命中缓存: calls=%d err=%v", calls, err)
	}
	// ttl=0 强制刷新
	if _, err := d.News(0); err != nil || calls != 2 {
		t.Errorf("ttl=0 应重新 fetch: calls=%d err=%v", calls, err)
	}
	// fetch 失败但已有缓存 → 回退旧数据
	fail = true
	if l3, err := d.News(0); err != nil || len(l3) != 1 {
		t.Errorf("失败应回退旧数据: len=%d err=%v", len(l3), err)
	}

	// 无缓存 + 失败 → 报错
	d2 := &dfClient{http: &http.Client{Transport: dfRTFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	})}}
	if _, err := d2.News(0); err == nil {
		t.Error("无缓存失败应报错")
	}
}
