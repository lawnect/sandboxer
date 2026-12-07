package guestagent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// 시험 실행 파일을 보조 프로세스로 다시 불러 쓴다: 첫 인자가 fs-helper이면 파일 보조 프로세스로, fake-chromium이면 가짜 Chromium으로 돈다.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "fs-helper" {
		os.Exit(RunFSHelper(os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 2 && os.Args[1] == "fake-chromium" {
		os.Exit(runFakeChromium(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

// 시험용 서버: root가 아닌 호스트에서도 돌도록 계정은 현재 사용자를 그대로 쓴다.
type testRig struct {
	t        *testing.T
	srv      *Server
	toSrv    *io.PipeWriter
	frames   chan map[string]any
	done     chan error
	logs     *lockedWriter
	nextID   int64
	cancel   context.CancelFunc
	stopOnce sync.Once
}

func newRig(t *testing.T, mod func(*Config)) *testRig {
	t.Helper()
	home := t.TempDir()
	cfg := Config{
		Build:   "test",
		Agent:   Account{Name: "agent", Home: home, Inherit: true},
		Browser: Account{Name: "browser", Home: home, Inherit: true},
		Paths:   Paths{DisplayDir: t.TempDir(), BrowserDir: t.TempDir()},
		HelperCommand: func(args ...string) []string {
			exe, _ := os.Executable()
			return append([]string{exe}, args...)
		},
	}
	if mod != nil {
		mod(&cfg)
	}
	logs := &lockedWriter{w: &bytes.Buffer{}}
	srv := New(cfg, NewLogger(logs))
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	r := &testRig{t: t, srv: srv, toSrv: inW, frames: make(chan map[string]any, 4096), done: make(chan error, 1), logs: logs, cancel: cancel}
	go func() { r.done <- srv.Serve(ctx, inR, outW); outW.Close() }()
	go func() {
		for {
			payload, err := ReadFrame(outR, MaxFrameBytes)
			if err != nil {
				close(r.frames)
				return
			}
			var m map[string]any
			if json.Unmarshal(payload, &m) != nil {
				t.Errorf("daemon sent invalid JSON: %s", payload)
				continue
			}
			r.frames <- m
		}
	}()
	t.Cleanup(func() { r.stop() })
	hello := r.next()
	if hello["t"] != "hello" || hello["version"] != float64(ProtocolVersion) {
		t.Fatalf("unexpected hello: %v", hello)
	}
	return r
}

func (r *testRig) stop() {
	r.stopOnce.Do(r.stopNow)
}

func (r *testRig) stopNow() {
	_ = r.toSrv.Close()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		r.t.Error("daemon did not stop within 10 seconds")
	}
	r.cancel()
}

func (r *testRig) next() map[string]any {
	r.t.Helper()
	select {
	case m, ok := <-r.frames:
		if !ok {
			r.t.Fatal("daemon output closed")
		}
		return m
	case <-time.After(30 * time.Second):
		r.t.Fatal("timed out waiting for a frame")
	}
	return nil
}

func (r *testRig) sendRaw(v any) {
	r.t.Helper()
	payload, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := WriteFrame(r.toSrv, payload, MaxFrameBytes); err != nil {
		r.t.Fatal(err)
	}
}

// start는 요청 하나를 보내고 id를 돌려준다.
func (r *testRig) start(op string, args any) int64 {
	r.nextID++
	r.sendRaw(map[string]any{"t": "req", "id": r.nextID, "op": op, "args": args})
	return r.nextID
}

type reply struct {
	OK     bool
	Result map[string]any
	Err    *RPCError
	Events []map[string]any
}

// wait는 id의 응답이 올 때까지의 프레임을 모은다. 다른 요청의 프레임은 버린다.
func (r *testRig) wait(id int64) reply {
	r.t.Helper()
	var out reply
	for {
		m := r.next()
		if int64(num(m["id"])) != id {
			continue
		}
		switch m["t"] {
		case "evt":
			out.Events = append(out.Events, m)
		case "res":
			if ok, _ := m["ok"].(bool); ok {
				out.OK = true
				out.Result, _ = m["result"].(map[string]any)
			} else if e, ok := m["error"].(map[string]any); ok {
				out.Err = &RPCError{Code: e["code"].(string), Message: e["message"].(string)}
			}
			return out
		}
	}
}

func (r *testRig) call(op string, args any) reply {
	r.t.Helper()
	return r.wait(r.start(op, args))
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

// data는 data 이벤트를 이어 붙인다.
func (rp reply) data(name string) []byte {
	var out []byte
	for _, e := range rp.Events {
		if e["name"] != name {
			continue
		}
		d, _ := e["data"].(map[string]any)
		b, _ := base64.StdEncoding.DecodeString(d["data"].(string))
		out = append(out, b...)
	}
	return out
}

func (rp reply) count(name string) int {
	n := 0
	for _, e := range rp.Events {
		if e["name"] == name {
			n++
		}
	}
	return n
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
