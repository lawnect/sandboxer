// Package egress는 게스트 TCP 연결이 나가는 정책을 담는다.
//
// ## 목적
//   - 관리 콘솔이 저장한 네트워크 설정(상위 프록시, 막을 대역, 허용 포트, 세션당 제한)을
//     Wisp 프록시가 재시작 없이 읽도록 한 곳에 모은다.
//   - 열린 프록시 세션 수를 센다(개요 화면).
//
// ## 파이프라인
//
//	콘솔 설정 저장 → [Holder.Set] → Wisp 스트림을 열 때마다 [Holder.Policy] 읽음
//
// ## 불변식
//   - [Policy]는 만든 뒤 바꾸지 않는다. 바꾸려면 새 값을 [Holder.Set]으로 교체한다.
//   - 교체는 새로 여는 스트림에만 적용한다. 이미 열린 스트림은 닫지 않는다.
//   - 읽는 쪽은 락 없이 항상 완성된 정책 하나를 본다.
package egress

import (
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Upstream은 상위 HTTP 프록시다. 비밀번호는 서버 메모리에만 있고 게스트에 가지 않는다.
type Upstream struct {
	Address  string // host:port
	Username string
	Password string
}

// Policy는 게스트 TCP 연결 한 번을 열 때 적용하는 규칙이다.
type Policy struct {
	// Ports는 허용 목적지 포트다.
	Ports []uint16
	// Deny는 기본 차단(내부망·메타데이터 등)에 더해 막을 대역이다.
	Deny []netip.Prefix
	// MaxStreams는 Wisp 세션 하나에서 동시에 열 수 있는 연결 수다.
	MaxStreams int
	// NewPerSecond는 Wisp 세션 하나가 1초에 새로 열 수 있는 연결 수다.
	NewPerSecond int
	// Upstream이 있으면 모든 연결을 그 프록시의 CONNECT로 낸다.
	Upstream *Upstream
}

// Default는 콘솔 설정이 없을 때의 정책이다(80·443, 세션당 32개, 초당 50개, 직접 연결).
func Default() *Policy {
	return &Policy{Ports: []uint16{80, 443}, MaxStreams: 32, NewPerSecond: 50}
}

// AllowsPort는 포트가 허용 목록에 있고 남용 포트([AbusePorts])가 아닌지 본다.
func (p *Policy) AllowsPort(port uint16) bool {
	if _, abuse := AbusePorts[port]; abuse {
		return false
	}
	return slices.Contains(p.Ports, port)
}

// Denies는 ip가 추가로 막을 대역에 드는지 본다. IPv4-mapped 주소는 IPv4로 풀어 비교한다.
func (p *Policy) Denies(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, prefix := range p.Deny {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *Policy) clone() *Policy {
	c := *p
	c.Ports = slices.Clone(p.Ports)
	c.Deny = slices.Clone(p.Deny)
	if p.Upstream != nil {
		u := *p.Upstream
		c.Upstream = &u
	}
	return &c
}

// Holder는 지금 적용 중인 정책과 열린 프록시 세션 수를 가진다.
type Holder struct {
	policy   atomic.Pointer[Policy]
	sessions atomic.Int64
}

// NewHolder는 p(없으면 [Default])로 시작하는 Holder를 만든다.
func NewHolder(p *Policy) *Holder {
	if p == nil {
		p = Default()
	}
	h := &Holder{}
	h.policy.Store(p.clone())
	return h
}

// Policy는 지금의 정책을 돌려준다. 돌려받은 값은 바꾸면 안 된다.
func (h *Holder) Policy() *Policy { return h.policy.Load() }

// Set은 정책을 교체한다. 새로 여는 스트림부터 적용된다.
func (h *Holder) Set(p *Policy) { h.policy.Store(p.clone()) }

// OpenSession은 열린 세션 수를 하나 올리고, 닫을 때 부를 함수를 돌려준다. 함수는 여러 번 불러도 한 번만 센다.
func (h *Holder) OpenSession() (done func()) {
	h.sessions.Add(1)
	var once sync.Once
	return func() { once.Do(func() { h.sessions.Add(-1) }) }
}

// Sessions는 지금 열린 프록시 세션 수다.
func (h *Holder) Sessions() int64 { return h.sessions.Load() }

// Bucket은 세션 하나의 새 연결 속도를 재는 토큰 통이다. 속도는 부를 때마다 받으므로
// 정책이 바뀌면 다음 호출부터 새 값을 쓴다.
type Bucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
	filled bool
}

// Allow는 새 연결 하나를 지금 열어도 되는지 본다. perSecond가 0 이하이면 제한하지 않는다.
// 통의 크기는 1초 분량이라 짧은 몰림은 받고 지속 속도는 perSecond로 눌린다.
func (b *Bucket) Allow(now time.Time, perSecond int) bool {
	if perSecond <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	capacity := float64(perSecond)
	if !b.filled {
		b.tokens, b.last, b.filled = capacity, now, true
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(capacity, b.tokens+elapsed*capacity)
		b.last = now
	}
	b.tokens = min(b.tokens, capacity)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
