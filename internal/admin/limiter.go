package admin

import (
	"net/netip"
	"sync"
	"time"
)

// limiter는 실패 횟수를 창(window) 안에서 세어 로그인 시도를 늦춘다. 메모리에만 두므로 재시작하면 비워진다.
type limiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	nextGC   time.Time
}

func newLimiter() *limiter { return &limiter{failures: map[string][]time.Time{}} }

const (
	failureWindow = 15 * time.Minute
	// ipLimit는 같은 접속 주소에서 창 안에 허용하는 실패 수, nameLimit는 같은 이름에 대한 실패 수다.
	ipLimit   = 10
	nameLimit = 20
	// maxLimiterKeys는 공격자가 임의 IP·이름을 쏟아내도 메모리가 무한히 늘어나지 않게 하는 상한이다.
	maxLimiterKeys = 16384
)

// rateLimitIP는 IPv6 주소를 /64 접두사로 묶고 IPv4-mapped IPv6을 IPv4로 풀어 속도 제한 우회를 막는다.
func rateLimitIP(raw string) string {
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return raw
	}
	addr = addr.Unmap()
	if addr.Is6() && !addr.IsLoopback() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

// blocked는 key가 한도에 걸렸는지, 걸렸다면 몇 초 뒤에 다시 시도할 수 있는지 돌려준다.
func (l *limiter) blocked(key string, limit int, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.prune(key, now)
	if len(recent) < limit {
		return false, 0
	}
	return true, recent[0].Add(failureWindow).Sub(now)
}

func (l *limiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.prune(key, now)
	if recent == nil && len(l.failures) >= maxLimiterKeys {
		l.gcLocked(now)
		if len(l.failures) >= maxLimiterKeys {
			// 만료 정리 후에도 가득 찼다면 가장 오래된 기록을 하나 비워 메모리 상한을 지킨다.
			var oldestKey string
			var oldestTime time.Time
			for k, list := range l.failures {
				if len(list) == 0 {
					delete(l.failures, k)
					continue
				}
				last := list[len(list)-1]
				if oldestKey == "" || last.Before(oldestTime) {
					oldestKey, oldestTime = k, last
				}
			}
			if oldestKey != "" {
				delete(l.failures, oldestKey)
			}
		}
	}
	l.failures[key] = append(recent, now)
	if now.After(l.nextGC) {
		l.gcLocked(now)
	}
}

func (l *limiter) gcLocked(now time.Time) {
	l.nextGC = now.Add(time.Minute)
	for k := range l.failures {
		l.prune(k, now)
	}
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}

// prune은 창 밖의 기록을 버리고 남은 목록을 돌려준다. 호출하는 쪽이 락을 잡고 있어야 한다.
func (l *limiter) prune(key string, now time.Time) []time.Time {
	list := l.failures[key]
	keep := list[:0]
	for _, t := range list {
		if now.Sub(t) < failureWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.failures, key)
		return nil
	}
	l.failures[key] = keep
	return keep
}
