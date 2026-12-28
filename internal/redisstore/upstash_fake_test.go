package redisstore

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRedis 进程内最小 RESP 服务器：只实现 redisstore 用到的命令（PING/GET/SET/DEL/SCAN），
// 用于不打真实 Redis 也能验证 Upstash 真实网络路径（New 的 Ping 成功 → *Upstash）。
type fakeRedis struct {
	mu   sync.Mutex
	data map[string]string
	ttl  map[string]int64 // SET 的 EX 秒数（-1 = 未带 EX）
	ln   net.Listener
	quit chan struct{}
	wg   sync.WaitGroup
}

func newFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeRedis{data: map[string]string{}, ttl: map[string]int64{}, ln: ln, quit: make(chan struct{})}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func(c net.Conn) {
				defer f.wg.Done()
				defer c.Close()
				f.serve(c)
			}(conn)
		}
	}()
	t.Cleanup(f.close)
	return f
}

func (f *fakeRedis) addr() string { return f.ln.Addr().String() }

func (f *fakeRedis) close() {
	select {
	case <-f.quit:
		return
	default:
	}
	close(f.quit)
	_ = f.ln.Close()
	f.wg.Wait()
}

func (f *fakeRedis) get(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data[key]
}

func (f *fakeRedis) ttlOf(key string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ttl[key]
}

func (f *fakeRedis) del(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, key)
	delete(f.ttl, key)
}

func (f *fakeRedis) serve(c net.Conn) {
	r := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	for {
		args, err := readRESPCommand(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(string(args[0]))
		switch cmd {
		case "HELLO":
			// 回错误让 go-redis 回退 RESP2（RESP3 的 hello 应答形态复杂，本假服务不需要）
			_, _ = w.WriteString("-ERR unknown command 'HELLO'\r\n")
		case "CLIENT":
			_, _ = w.WriteString("+OK\r\n")
		case "PING":
			if len(args) > 1 {
				writeBulk(w, string(args[1]))
			} else {
				_, _ = w.WriteString("+PONG\r\n")
			}
		case "SET":
			f.mu.Lock()
			f.data[string(args[1])] = string(args[2])
			f.ttl[string(args[1])] = -1
			for i := 3; i+1 < len(args); i++ {
				if strings.EqualFold(string(args[i]), "EX") {
					if n, err := strconv.ParseInt(string(args[i+1]), 10, 64); err == nil {
						f.ttl[string(args[1])] = n
					}
				}
			}
			f.mu.Unlock()
			_, _ = w.WriteString("+OK\r\n")
		case "GET":
			f.mu.Lock()
			v, ok := f.data[string(args[1])]
			f.mu.Unlock()
			if !ok {
				_, _ = w.WriteString("$-1\r\n")
			} else {
				writeBulk(w, v)
			}
		case "DEL":
			f.mu.Lock()
			n := 0
			for _, k := range args[1:] {
				if _, ok := f.data[string(k)]; ok {
					n++
					delete(f.data, string(k))
					delete(f.ttl, string(k))
				}
			}
			f.mu.Unlock()
			_, _ = w.WriteString(":" + strconv.Itoa(n) + "\r\n")
		case "SCAN":
			pattern := ""
			for i := 1; i+1 < len(args); i++ {
				if strings.EqualFold(string(args[i]), "MATCH") {
					pattern = string(args[i+1])
				}
			}
			f.mu.Lock()
			keys := make([]string, 0, len(f.data))
			for k := range f.data {
				if matchPattern(pattern, k) {
					keys = append(keys, k)
				}
			}
			f.mu.Unlock()
			_, _ = w.WriteString("*2\r\n$1\r\n0\r\n*" + strconv.Itoa(len(keys)) + "\r\n")
			for _, k := range keys {
				writeBulk(w, k)
			}
		default:
			_, _ = w.WriteString("-ERR unknown command '" + cmd + "'\r\n")
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

func writeBulk(w *bufio.Writer, s string) {
	_, _ = w.WriteString("$" + strconv.Itoa(len(s)) + "\r\n" + s + "\r\n")
}

// matchPattern 仅支持 glob 的 "*" 与 "?"（redisstore 只用到 prefix*）。
func matchPattern(pattern, s string) bool {
	if pattern == "" {
		return true
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts); i++ {
		last := i == len(parts)-1
		if last {
			return strings.HasSuffix(s, parts[i])
		}
		idx := strings.Index(s, parts[i])
		if idx < 0 {
			return false
		}
		s = s[idx+len(parts[i]):]
	}
	return true
}

// readRESPCommand 读一条 RESP 数组命令（go-redis 发出的都是 bulk string 数组）。
func readRESPCommand(r *bufio.Reader) ([][]byte, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		fields := strings.Fields(line)
		out := make([][]byte, len(fields))
		for i, f := range fields {
			out[i] = []byte(f)
		}
		return out, nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([][]byte, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if !strings.HasPrefix(hdr, "$") {
			return nil, io.ErrUnexpectedEOF
		}
		ln, err := strconv.Atoi(hdr[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, ln+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, buf[:ln])
	}
	return args, nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("超时未满足: %s", what)
}

// TestNewWithFakeRedisAndUpstashOperations 走真实网络路径：New → Ping 成功 → *Upstash →
// SetBind/DelBind/SaveState/LoadState/LoadBinds → Close。
func TestNewWithFakeRedisAndUpstashOperations(t *testing.T) {
	f := newFakeRedis(t)
	st := New("redis://"+f.addr(), "")
	u, ok := st.(*Upstash)
	if !ok {
		t.Fatalf("Ping 成功应返回 *Upstash，got %T", st)
	}
	t.Cleanup(func() { _ = u.Close() })

	u.SetBind("k1", "u1", 0)
	waitFor(t, "SetBind k1 写入", func() bool { return f.get(bindKey("k1")) == "u1" })
	if got := f.ttlOf(bindKey("k1")); got != int64(keyTTL/time.Second) {
		t.Errorf("SetBind 默认 TTL = %d 秒, want %d", got, int64(keyTTL/time.Second))
	}

	u.SetBind("k2", "u2", time.Minute)
	waitFor(t, "SetBind k2 自定义 TTL", func() bool { return f.get(bindKey("k2")) == "u2" })
	if got := f.ttlOf(bindKey("k2")); got != 60 {
		t.Errorf("SetBind 自定义 TTL = %d 秒, want 60", got)
	}

	binds := u.LoadBinds()
	if len(binds) != 2 || binds["k1"] != "u1" || binds["k2"] != "u2" {
		t.Errorf("LoadBinds = %v", binds)
	}

	u.DelBind("k1")
	waitFor(t, "DelBind k1", func() bool { return f.get(bindKey("k1")) == "" })

	if _, ok := u.LoadState(); ok {
		t.Error("无 state 时 LoadState 应返回 ok=false")
	}
	u.SaveState([]byte(`{"x":1}`))
	waitFor(t, "SaveState 写入", func() bool { return f.get(stateKey) == `{"x":1}` })
	if got := f.ttlOf(stateKey); got != int64(keyTTL/time.Second) {
		t.Errorf("SaveState TTL = %d 秒, want %d", got, int64(keyTTL/time.Second))
	}
	if data, ok := u.LoadState(); !ok || string(data) != `{"x":1}` {
		t.Errorf("LoadState = %q %v", data, ok)
	}
	if err := u.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// TestNewPingFailureFallsBackToNoop 连接不可达 → 降级 Noop（不因 Redis 不可用而失败）。
func TestNewPingFailureFallsBackToNoop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	if st := New("redis://"+addr, ""); func() bool { _, ok := st.(Noop); return !ok }() {
		t.Fatalf("Ping 失败应降级 Noop，got %T", st)
	}
}
