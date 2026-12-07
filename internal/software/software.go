// Package software는 이미지에 미리 설치할 소프트웨어 목록을 검증하고 파일로 주고받는다.
//
// ## 목적
//   - 관리 콘솔이 저장한 Debian·pip·npm 목록을 이미지 도구가 읽는 텍스트 파일로 내보낸다.
//   - 이미지 도구가 apt·pip·npm에 넘기기 전에 같은 규칙으로 다시 검증한다(콘솔을 믿지 않는다).
//
// ## 파이프라인
//
//	콘솔 저장 → [Export] → <데이터 폴더>/software/{packages,pip,npm}.txt
//	이미지 빌드 → [Read] → [Validate] → [Merge](레시피 기본 목록 + 추가 목록) → 설치
//
// ## 불변식
//   - 이름은 패키지 이름(과 선택적 버전)만 허용한다. URL·경로·옵션·VCS 주소는 거절한다.
//   - 기본 목록(`image/config/*.txt`)은 항상 먼저 설치되고, 콘솔 목록은 거기에 더해진다.
//   - 파일은 임시 파일에 쓴 뒤 이름을 바꿔 저장하므로 읽는 쪽이 반쯤 쓴 파일을 보지 않는다.
package software

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Kind는 목록 종류이자 레시피 파일 이름(확장자 제외)이다.
type Kind string

const (
	Debian Kind = "packages"
	Pip    Kind = "pip"
	Npm    Kind = "npm"
)

// Kinds는 모든 목록 종류를 고정된 순서로 돌려준다.
var Kinds = []Kind{Debian, Pip, Npm}

const (
	// MaxEntries는 목록 하나의 최대 항목 수다.
	MaxEntries = 500
	// MaxLength는 항목 하나의 최대 길이다.
	MaxLength = 214
)

var (
	// Debian 정책의 패키지 이름. 끝의 '-'는 apt에서 "제거"를 뜻하므로 받지 않는다.
	debianName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*[a-z0-9+.]$`)
	// PEP 503 이름에 선택적으로 ==버전을 붙인 꼴.
	pipName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?(?:==[A-Za-z0-9][A-Za-z0-9._+!-]*)?$`)
	// npm 이름(@범위/이름 가능)에 선택적으로 @버전을 붙인 꼴.
	npmName = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*(?:@[A-Za-z0-9][A-Za-z0-9._+-]*)?$`)
)

// Reason은 거절 이유를 뜻하는 안정적인 코드다. 화면이 사람 말로 바꾼다.
type Reason string

const (
	ReasonEmpty     Reason = "empty"
	ReasonTooLong   Reason = "too_long"
	ReasonTooMany   Reason = "too_many"
	ReasonFormat    Reason = "bad_format"
	ReasonDuplicate Reason = "duplicate"
)

// Check는 항목 하나가 kind의 이름 규칙에 맞는지 본다. 맞으면 빈 문자열을 돌려준다.
func Check(kind Kind, name string) Reason {
	var re *regexp.Regexp
	switch kind {
	case Debian:
		re = debianName
	case Pip:
		re = pipName
	case Npm:
		re = npmName
	default:
		return ReasonFormat
	}
	switch {
	case name == "":
		return ReasonEmpty
	case len(name) > MaxLength:
		return ReasonTooLong
	case !re.MatchString(name):
		return ReasonFormat
	}
	return ""
}

// ListError는 목록 안의 어느 항목이 왜 거절됐는지 알려 준다.
type ListError struct {
	Kind   Kind
	Index  int // 0부터. 항목이 아니라 목록 전체의 문제(너무 많음)면 -1
	Name   string
	Reason Reason
}

func (e *ListError) Error() string {
	if e.Index < 0 {
		return fmt.Sprintf("%s list: %s", e.Kind, e.Reason)
	}
	return fmt.Sprintf("%s list entry %d %q: %s", e.Kind, e.Index+1, e.Name, e.Reason)
}

// Validate는 목록을 검사하고 앞뒤 공백을 걷어 낸 사본을 돌려준다.
func Validate(kind Kind, names []string) ([]string, error) {
	if len(names) > MaxEntries {
		return nil, &ListError{Kind: kind, Index: -1, Reason: ReasonTooMany}
	}
	clean := make([]string, 0, len(names))
	seen := map[string]bool{}
	for i, raw := range names {
		name := strings.TrimSpace(raw)
		if reason := Check(kind, name); reason != "" {
			return nil, &ListError{Kind: kind, Index: i, Name: raw, Reason: reason}
		}
		if seen[name] {
			return nil, &ListError{Kind: kind, Index: i, Name: raw, Reason: ReasonDuplicate}
		}
		seen[name] = true
		clean = append(clean, name)
	}
	return clean, nil
}

// Parse는 레시피 형식의 텍스트에서 항목을 뽑는다. 빈 줄과 '#' 줄은 건너뛴다.
func Parse(data []byte) ([]string, error) {
	var names []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return names, nil
}

// Format은 목록을 레시피 형식의 텍스트로 만든다.
func Format(kind Kind, names []string) []byte {
	var out bytes.Buffer
	fmt.Fprintf(&out, "# Managed by the admin console (%s). Edit the list there.\n", kind)
	for _, name := range names {
		out.WriteString(name + "\n")
	}
	return out.Bytes()
}

// Merge는 기본 목록 뒤에 추가 목록을 붙이되, 이미 있는 항목은 한 번만 둔다.
func Merge(defaults, extras []string) []string {
	merged := append([]string(nil), defaults...)
	seen := map[string]bool{}
	for _, name := range defaults {
		seen[name] = true
	}
	for _, name := range extras {
		if !seen[name] {
			seen[name] = true
			merged = append(merged, name)
		}
	}
	return merged
}

// Dir는 데이터 폴더 안에서 목록 파일이 있는 폴더다.
func Dir(dataDir string) string { return filepath.Join(dataDir, "software") }

// Export는 목록을 <dataDir>/software/ 아래 파일로 저장한다. 파일마다 임시 파일을 거쳐 이름을 바꾼다.
func Export(dataDir string, lists map[Kind][]string) error {
	dir := Dir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, kind := range Kinds {
		file, err := os.CreateTemp(dir, "."+string(kind)+"-*.tmp")
		if err != nil {
			return err
		}
		_, err = file.Write(Format(kind, lists[kind]))
		if err == nil {
			err = file.Chmod(0o644)
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(file.Name(), filepath.Join(dir, string(kind)+".txt"))
		}
		if err != nil {
			os.Remove(file.Name())
			return fmt.Errorf("write %s list: %w", kind, err)
		}
	}
	return nil
}

// Read는 <dataDir>/software/ 의 목록을 읽어 검증한다. 없는 파일은 빈 목록이다.
func Read(dataDir string) (map[Kind][]string, error) {
	lists := map[Kind][]string{}
	for _, kind := range Kinds {
		data, err := os.ReadFile(filepath.Join(Dir(dataDir), string(kind)+".txt"))
		if errors.Is(err, os.ErrNotExist) {
			lists[kind] = nil
			continue
		}
		if err != nil {
			return nil, err
		}
		parsed, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s.txt: %w", kind, err)
		}
		names, err := Validate(kind, parsed)
		if err != nil {
			return nil, fmt.Errorf("%s.txt: %w", kind, err)
		}
		lists[kind] = names
	}
	return lists, nil
}
