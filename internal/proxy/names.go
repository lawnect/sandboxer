package proxy

import (
	"strings"
)

// 상위 프록시 모드에서는 서버가 이름을 풀지 않는다. 상위 프록시가 풀 주소를 서버는 볼 수 없으므로,
// 이름 자체가 내부 자원을 가리키거나 숫자 주소를 이름으로 위장한 경우를 이름 모양으로만 막는다.

// deniedNameSuffixes는 내부 자원을 가리키는 이름의 끝부분이다(점으로 구분된 끝 라벨 단위로 비교한다).
var deniedNameSuffixes = []string{
	"localhost", "local", "localdomain", "internal", "intranet", "lan", "home.arpa", "in-addr.arpa", "ip6.arpa", "onion",
}

// NameDenial은 이름이 상위 프록시 모드에서 거절되는 이유다. 허용되면 빈 문자열이다.
// 이름은 소문자로 바꾸고 끝점을 뗀 값이어야 한다([normalizeName]).
func NameDenial(name string) string {
	if name == "" || len(name) > 253 {
		return "name is empty or longer than 253 characters"
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		// 한 라벨 이름은 상위 프록시의 검색 도메인으로 내부 서버가 될 수 있다(예: metadata, intranet).
		return "single-label name (could resolve to an internal host)"
	}
	for _, label := range labels {
		if !validLabel(label) {
			return "name has an invalid label"
		}
	}
	last := labels[len(labels)-1]
	// 마지막 라벨이 숫자이거나 0x로 시작하면 URL·리졸버가 정수나 16진수 IPv4(2130706433, 0x7f.1)로 읽는다.
	if allDigits(last) || strings.HasPrefix(last, "0x") {
		return "last label looks like a number (disguised IPv4 address)"
	}
	for _, suffix := range deniedNameSuffixes {
		if name == suffix || strings.HasSuffix(name, "."+suffix) {
			return "name ends in ." + suffix + " (internal name)"
		}
	}
	return ""
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// validLabel은 영문 소문자·숫자·하이픈·밑줄만 쓰고 하이픈으로 시작하거나 끝나지 않는 1~63자 라벨인지 본다.
// 비 ASCII 이름은 호출한 쪽이 punycode로 바꿔 보내야 하고, 그렇지 않으면 여기서 거절된다.
func validLabel(label string) bool {
	if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// normalizeName은 이름을 소문자로 바꾸고 끝점 하나를 뗀다.
func normalizeName(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
