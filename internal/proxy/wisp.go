// Package proxy는 게스트의 TCP와 DNS를 밖으로 내보내는 Wisp 프록시다.
//
// ## 목적
//   - 게스트가 닿을 수 있는 목적지를 서버가 정한다. 내부 대역·서버 자신·남용 포트·콘솔이 더한 대역은 막고,
//     이름은 한 번만 풀어 검사한 주소에 고정한다(DNS rebinding 방어).
//   - 직접 연결하거나, 콘솔에 상위 프록시가 있으면 상위 프록시를 거친다(자격 증명은 서버에만 있다).
//   - 세션마다 연결 수와 새 연결 속도를 제한하고, 거절·남용은 내용 없이 이유와 목적지로만 기록한다.
//
// ## 파이프라인
//
//	WebSocket → [Wisp.Serve] → 스트림 열기 요청 → [Connector.Check](포트·주소·이름) → [Connector.Connect]
//	  → 직접 TCP | 상위 프록시 CONNECT | 포트 80은 HTTP 전달([forwarder])
//
// ## 불변식
//   - 정책은 스트림을 열 때마다 [egress.Holder]에서 새로 읽는다. 콘솔에서 저장한 값이 재시작 없이 다음 연결부터 적용된다.
//   - 운영 모드의 연결은 프록시 세션([Lease])에 매이고, 세션이 끝나면(만료·호스트 비활성) 연결과 모든 스트림이 닫힌다.
//   - 로그에는 세션 id를 남기지 않는다. 세션은 [Lease.Label]이라는 별칭으로만 부른다.
package proxy

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lawnect/sandboxer/internal/egress"
)

func frame(kind byte, id uint32, payload []byte) []byte {
	b := make([]byte, 5+len(payload))
	b[0] = kind
	binary.LittleEndian.PutUint32(b[1:], id)
	copy(b[5:], payload)
	return b
}

// Wisp 닫힘 사유(Wisp v1).
const (
	closeInvalid     = 0x41
	closeUnreachable = 0x42
	closeTimeout     = 0x43
	closeBlocked     = 0x48
	closeThrottled   = 0x49
)

// Lease는 이 연결이 쥔 프록시 세션이다. 운영 모드에서만 있고, 개발 모드는 nil이다.
type Lease interface {
	// Done은 세션이 끝나면 닫히는 채널이다. Reason은 끝난 이유(expired, revoked)다.
	Done() <-chan struct{}
	Reason() string
	// Bucket은 세션의 새 연결 속도 통이다. 연결이 끊겼다 다시 붙어도 같은 통이라 재접속으로 속도 제한을 피할 수 없다.
	Bucket() *egress.Bucket
	// Label은 로그에 남길 별칭이다. 세션 id에서 되짚을 수 없다.
	Label() string
}

// Wisp는 게스트 하나의 Wisp 연결을 처리하는 핸들러다.
type Wisp struct {
	Connector *Connector
	Egress    *egress.Holder
	// CheckOrigin이 없으면 요청 Host와 같은 출처(http://Host)만 받는다.
	CheckOrigin func(r *http.Request) bool
	// PingEvery와 PongWait는 끊어진 연결을 알아채는 주기다(비우면 20초, 60초).
	PingEvery, PongWait time.Duration
}

// counters는 연결 하나의 거절·전송량 집계다. 끝날 때 한 줄로 남긴다.
type counters struct {
	opened, refused, throttled atomic.Int64
	toGuest, fromGuest         atomic.Int64
}

type stream struct {
	conn        net.Conn
	destination string
	started     time.Time
	toGuest     atomic.Int64
	fromGuest   atomic.Int64
	out         chan []byte
	closed      chan struct{}
	once        sync.Once
}

// finish는 스트림 연결을 닫고 목적지·전송량을 디버그 기록으로 남긴다. 여러 번 불러도 한 번만 한다.
func (s *stream) finish(log *slog.Logger) {
	s.once.Do(func() {
		close(s.closed)
		s.conn.Close()
		log.Debug("wisp stream closed", "destination", s.destination, "bytesToGuest", s.toGuest.Load(),
			"bytesFromGuest", s.fromGuest.Load(), "duration", time.Since(s.started).Round(time.Millisecond))
	})
}

// Serve는 r을 WebSocket으로 올려 Wisp 스트림을 처리한다. 연결이 끝날 때까지 돌려주지 않는다.
func (h *Wisp) Serve(w http.ResponseWriter, r *http.Request, lease Lease) {
	check := h.CheckOrigin
	if check == nil {
		check = func(req *http.Request) bool { return req.Header.Get("Origin") == "http://"+req.Host }
	}
	upgrader := websocket.Upgrader{CheckOrigin: check}
	ws, err := upgrader.Upgrade(w, r, w.Header())
	if err != nil {
		return
	}
	defer ws.Close()
	defer h.Egress.OpenSession()()
	pingEvery, pongWait := h.PingEvery, h.PongWait
	if pingEvery == 0 {
		pingEvery = 20 * time.Second
	}
	if pongWait == 0 {
		pongWait = 60 * time.Second
	}
	label := "dev"
	if lease != nil {
		label = lease.Label()
	}
	log := slog.With("session", label)
	started := time.Now()
	var total counters
	defer func() {
		log.Info("wisp connection closed", "duration", time.Since(started).Round(time.Millisecond),
			"streams", total.opened.Load(), "refused", total.refused.Load(), "throttled", total.throttled.Load(),
			"bytesToGuest", total.toGuest.Load(), "bytesFromGuest", total.fromGuest.Load())
	}()

	ws.SetReadLimit(128 << 10)
	ws.SetReadDeadline(time.Now().Add(pongWait))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(pongWait)) })
	var writes sync.Mutex
	send := func(kind byte, id uint32, data []byte) error {
		writes.Lock()
		defer writes.Unlock()
		ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, frame(kind, id, data))
	}

	finished := make(chan struct{})
	defer close(finished)
	connCtx, connCancel := context.WithCancel(r.Context())
	defer connCancel()
	// 끊어진 연결을 알아채려고 주기적으로 ping을 보낸다. pong이 오지 않으면 읽기 기한이 지나 연결이 닫힌다.
	go func() {
		ticker := time.NewTicker(pingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)) != nil {
					return
				}
			case <-finished:
				return
			}
		}
	}()
	if lease != nil {
		// 세션이 끝나면(만료·호스트 비활성) 진행 중인 다이얼도 취소하고 닫음 프레임을 보낸 뒤 연결을 끊는다.
		go func() {
			select {
			case <-lease.Done():
				connCancel()
				log.Info("wisp connection closed by the proxy session", "reason", lease.Reason())
				message := websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "proxy session "+lease.Reason())
				ws.WriteControl(websocket.CloseMessage, message, time.Now().Add(2*time.Second))
				ws.Close()
			case <-finished:
			}
		}()
	}

	credit := []byte{1, 0, 0, 0}
	if send(3, 0, credit) != nil {
		return
	}
	bucket := &egress.Bucket{}
	if lease != nil {
		bucket = lease.Bucket()
	}
	streams := map[uint32]*stream{}
	var sockets sync.Mutex
	defer func() {
		sockets.Lock()
		defer sockets.Unlock()
		for _, s := range streams {
			s.finish(log)
		}
	}()
	for {
		t, b, err := ws.ReadMessage()
		if err != nil || t != websocket.BinaryMessage || len(b) < 5 {
			return
		}
		ws.SetReadDeadline(time.Now().Add(pongWait))
		id := binary.LittleEndian.Uint32(b[1:])
		if id == 0 {
			return
		}
		sockets.Lock()
		current := streams[id]
		count := len(streams)
		sockets.Unlock()
		switch b[0] {
		case 1:
			if current != nil {
				return
			}
			if len(b) < 9 || b[5] != 1 {
				if send(4, id, []byte{closeInvalid}) != nil {
					return
				}
				continue
			}
			// 정책은 스트림을 열 때마다 새로 읽는다. 콘솔에서 바꾼 값이 이 연결의 다음 스트림부터 적용된다.
			pol := h.Egress.Policy()
			host := string(b[8:])
			port := binary.LittleEndian.Uint16(b[6:])
			if count >= pol.MaxStreams || !bucket.Allow(time.Now(), pol.NewPerSecond) {
				total.throttled.Add(1)
				log.Warn("wisp stream refused: per-session limit", "destination", logName(host), "port", port,
					"open", count, "maxStreams", pol.MaxStreams, "perSecond", pol.NewPerSecond)
				if send(4, id, []byte{closeThrottled}) != nil {
					return
				}
				continue
			}
			ctx, cancel := context.WithTimeout(connCtx, 8*time.Second)
			conn, destination, err := h.open(ctx, pol, host, port)
			cancel()
			if err != nil {
				total.refused.Add(1)
				reason := closeReason(err)
				// 거절·실패 기록: 목적지, 이유, 어느 쪽이 막았는지. 전송 내용은 남기지 않는다.
				log.Warn("wisp connect refused", "destination", logName(host), "port", port, "reason", err,
					"viaUpstream", pol.Upstream != nil, "closeReason", reason)
				if send(4, id, []byte{reason}) != nil {
					return
				}
				continue
			}
			total.opened.Add(1)
			s := &stream{conn: conn, destination: destination, started: time.Now(), out: make(chan []byte, 8), closed: make(chan struct{})}
			sockets.Lock()
			streams[id] = s
			sockets.Unlock()
			// 스트림 쓰기를 별도 고루틴으로 돌려 느린 원격 상대가 전체 WebSocket 읽기·Pong을 막지 않게 한다.
			go func(id uint32, s *stream) {
				for {
					select {
					case <-s.closed:
						return
					case payload := <-s.out:
						s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
						if _, err := s.conn.Write(payload); err != nil {
							sockets.Lock()
							if streams[id] == s {
								delete(streams, id)
							}
							sockets.Unlock()
							s.finish(log)
							return
						}
						total.fromGuest.Add(int64(len(payload)))
						s.fromGuest.Add(int64(len(payload)))
						if send(3, id, credit) != nil {
							ws.Close()
							return
						}
					}
				}
			}(id, s)
			go func(id uint32, s *stream) {
				defer s.finish(log)
				buf := make([]byte, 32<<10)
				for {
					n, err := s.conn.Read(buf)
					if n > 0 {
						total.toGuest.Add(int64(n))
						s.toGuest.Add(int64(n))
						if send(2, id, buf[:n]) != nil {
							ws.Close()
							return
						}
					}
					if err != nil {
						sockets.Lock()
						removed := streams[id] == s
						if removed {
							delete(streams, id)
						}
						sockets.Unlock()
						if removed {
							reason := byte(3)
							if errors.Is(err, io.EOF) {
								reason = 2
							}
							if send(4, id, []byte{reason}) != nil {
								ws.Close()
							}
						}
						return
					}
				}
			}(id, s)
		case 2:
			if current == nil {
				if send(4, id, []byte{closeInvalid}) != nil {
					return
				}
				continue
			}
			payload := append([]byte(nil), b[5:]...)
			select {
			case current.out <- payload:
			case <-current.closed:
			default:
				// 크레딧을 넘겨 송신 큐가 가득 찼으면 해당 스트림만 닫는다.
				sockets.Lock()
				if streams[id] == current {
					delete(streams, id)
				}
				sockets.Unlock()
				current.finish(log)
				if send(4, id, []byte{closeThrottled}) != nil {
					return
				}
			}
		case 4:
			if current != nil {
				sockets.Lock()
				delete(streams, id)
				sockets.Unlock()
				current.finish(log)
			}
		default:
			return
		}
	}
}

// open은 게스트가 요청한 목적지를 검사하고 연결한다. 돌려주는 문자열은 로그용 목적지다.
func (h *Wisp) open(ctx context.Context, pol *egress.Policy, host string, port uint16) (net.Conn, string, error) {
	target, err := h.Connector.Check(ctx, host, port, pol)
	if err != nil {
		return nil, "", err
	}
	conn, err := h.Connector.Connect(ctx, pol, target)
	if err != nil {
		return nil, "", err
	}
	return conn, target.Address(), nil
}

// closeReason은 연결 실패를 Wisp 닫힘 사유로 바꾼다. 게스트에는 이 숫자만 가고 이유 문장은 서버 로그에만 남는다.
func closeReason(err error) byte {
	var upstream *egress.UpstreamError
	switch {
	case errors.Is(err, ErrDenied):
		return closeBlocked
	case errors.As(err, &upstream) && upstream.Status == http.StatusForbidden:
		return closeBlocked
	case errors.Is(err, context.DeadlineExceeded):
		return closeTimeout
	}
	return closeUnreachable
}
