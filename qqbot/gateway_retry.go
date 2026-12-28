package qqbot

import (
	"context"
	"errors"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Two attempts share the caller deadline; only the inference HTTP request is retried.
func gatewayRetryDelay(resp *http.Response, err error, now time.Time) (time.Duration, bool) {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, false
		}
		if e, ok := err.(net.Error); !ok || !e.Timeout() {
			return 0, false
		}
	} else {
		if resp == nil {
			return 0, false
		}
		switch resp.StatusCode {
		case 429, 502, 503, 504:
		default:
			return 0, false
		}
	}
	delay := 250*time.Millisecond + time.Duration(rand.Intn(151))*time.Millisecond
	if resp != nil {
		h := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if h != "" {
			if secs, e := strconv.Atoi(h); e == nil && secs >= 0 {
				if secs > 86400 {
					return 0, false
				}
				return time.Duration(secs) * time.Second, true
			}
			if date, e := http.ParseTime(h); e == nil {
				d := date.Sub(now)
				if d < 0 {
					d = 0
				}
				return d, true
			}
			return 0, false
		}
	}
	return delay, true
}

func doGatewayRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	delay, retry := gatewayRetryDelay(resp, err, time.Now())
	if !retry || req.Context().Err() != nil || req.GetBody == nil {
		return resp, err
	}
	deadline, ok := req.Context().Deadline()
	// Leave meaningful inference time; never shorten an upstream cooldown to retry early.
	if !ok || time.Until(deadline) < delay+time.Second {
		return resp, err
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	log.Printf("[qqbot] gateway stage=retry attempt=2 status=%d delay_ms=%d remaining_ms=%d", status, delay.Milliseconds(), time.Until(deadline).Milliseconds())
	if resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
	}
	next := req.Clone(req.Context())
	next.Body, err = req.GetBody()
	if err != nil {
		return nil, err
	}
	return client.Do(next)
}
