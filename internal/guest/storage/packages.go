package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/lawnect/sandboxer/internal/software"
)

// PackageLists는 호스트가 welcome 설정으로 보낸 미리 설치할 목록이다.
//
// ## 목적
//   - 호스트 관리자가 정한 Debian·pip·npm 꾸러미를 root가 AI에게 제어를 넘기기 전에 설치한다.
//
// ## 파이프라인
//
//	페이지(root) → sandboxer-guest packages install(JSON 표준 입력) → [Install]
//	  → 이름 검증 → 망 준비 대기 → 종류마다 "없는 것만" 설치 → 표식 파일
//
// ## 불변식
//   - 이름은 관리 콘솔과 같은 규칙으로 다시 검증한다. URL·경로·옵션은 거절한다.
//   - 이미 설치돼 있으면 건너뛴다. 이미지가 바뀌면 시스템 층이 새로 시작하므로 자연히 다시 설치된다.
//   - AI(agent 계정)는 이 목록을 바꿀 수 없다. 이 명령은 root만 돌린다.
//   - 게스트에는 프록시 설정이 필요 없다. 외부 접속은 서버의 Wisp가 상위 프록시 설정을 따라 처리한다.
type PackageLists struct {
	Debian []string `json:"debian,omitempty"`
	Pip    []string `json:"pip,omitempty"`
	Npm    []string `json:"npm,omitempty"`
}

// Empty는 설치할 것이 하나도 없는지 알려 준다.
func (l PackageLists) Empty() bool { return len(l.Debian)+len(l.Pip)+len(l.Npm) == 0 }

// InstallReport는 설치가 한 일이다.
type InstallReport struct {
	Installed map[string][]string `json:"installed"`
	Skipped   map[string][]string `json:"skipped"`
}

const packageMarker = "/var/lib/sandboxer/packages.json"

// Validate는 세 목록을 관리 콘솔과 같은 규칙으로 검증하고 공백을 정리한 사본을 돌려준다.
func (l PackageLists) Validate() (PackageLists, error) {
	var out PackageLists
	var err error
	if out.Debian, err = software.Validate(software.Debian, l.Debian); err != nil {
		return PackageLists{}, err
	}
	if out.Pip, err = software.Validate(software.Pip, l.Pip); err != nil {
		return PackageLists{}, err
	}
	if out.Npm, err = software.Validate(software.Npm, l.Npm); err != nil {
		return PackageLists{}, err
	}
	return out, nil
}

// Install은 목록에서 아직 없는 꾸러미만 설치한다. log가 있으면 진행 줄을 보낸다.
func (g *Guest) Install(ctx context.Context, lists PackageLists, log func(string)) (*InstallReport, error) {
	lists, err := lists.Validate()
	if err != nil {
		return nil, fail(CodeInternal, "the package list is not valid", err)
	}
	report := &InstallReport{Installed: map[string][]string{}, Skipped: map[string][]string{}}
	if lists.Empty() {
		return report, nil
	}
	say := func(format string, a ...any) {
		if log != nil {
			log(fmt.Sprintf(format, a...))
		}
	}
	// 망이 준비될 때까지 기다린다. 주소를 받지 못했으면 설치할 수 없다.
	if res, err := g.Run(ctx, "/usr/lib/kw/net", "wait"); err != nil {
		return nil, fail(CodeInternal, "network check did not start", err)
	} else if res.ExitCode != 0 {
		return nil, fail(CodeInternal, "the network is not ready: "+clip(res.Output), nil)
	}
	if len(lists.Debian) > 0 {
		missing, err := g.missingDebian(ctx, lists.Debian)
		if err != nil {
			return nil, err
		}
		report.record("debian", lists.Debian, missing)
		if len(missing) > 0 {
			say("apt update")
			if res, err := g.Run(ctx, "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "update", "-q"); err != nil || res.ExitCode != 0 {
				return nil, fail(CodeInternal, "apt-get update failed: "+clip(res.Output), err)
			}
			say("apt install %s", strings.Join(missing, " "))
			args := append([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "-q", "--no-install-recommends"}, missing...)
			if res, err := g.Run(ctx, "env", args...); err != nil || res.ExitCode != 0 {
				return nil, fail(CodeInternal, "apt-get install failed: "+clip(res.Output), err)
			}
		}
	}
	if len(lists.Pip) > 0 {
		missing, err := g.missingPip(ctx, lists.Pip)
		if err != nil {
			return nil, err
		}
		report.record("pip", lists.Pip, missing)
		if len(missing) > 0 {
			say("pip install %s", strings.Join(missing, " "))
			args := append([]string{"-m", "pip", "install", "--break-system-packages", "--disable-pip-version-check", "--no-input", "-q"}, missing...)
			if res, err := g.Run(ctx, "python3", args...); err != nil || res.ExitCode != 0 {
				return nil, fail(CodeInternal, "pip install failed: "+clip(res.Output), err)
			}
		}
	}
	if len(lists.Npm) > 0 {
		missing, err := g.missingNpm(ctx, lists.Npm)
		if err != nil {
			return nil, err
		}
		report.record("npm", lists.Npm, missing)
		if len(missing) > 0 {
			say("npm install %s", strings.Join(missing, " "))
			args := append([]string{"install", "-g", "--no-fund", "--no-audit", "--loglevel=error"}, missing...)
			if res, err := g.Run(ctx, "npm", args...); err != nil || res.ExitCode != 0 {
				return nil, fail(CodeInternal, "npm install failed: "+clip(res.Output), err)
			}
		}
	}
	if err := g.writeMarker(lists, report); err != nil {
		return nil, fail(CodeInternal, "cannot write the package marker", err)
	}
	return report, nil
}

func (r *InstallReport) record(kind string, want, missing []string) {
	lack := map[string]bool{}
	for _, m := range missing {
		lack[m] = true
	}
	r.Installed[kind] = append([]string{}, missing...)
	for _, w := range want {
		if !lack[w] {
			r.Skipped[kind] = append(r.Skipped[kind], w)
		}
	}
}

func (g *Guest) writeMarker(lists PackageLists, report *InstallReport) error {
	path := g.path(packageMarker)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(map[string]any{
		"lists": lists, "report": report, "at": g.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// missingDebian은 dpkg가 "설치됨"으로 기록하지 않은 꾸러미를 찾는다.
func (g *Guest) missingDebian(ctx context.Context, names []string) ([]string, error) {
	var missing []string
	for _, name := range names {
		res, err := g.Run(ctx, "dpkg-query", "-W", "-f", "${db:Status-Abbrev}", name)
		if err != nil {
			return nil, fail(CodeInternal, "dpkg-query did not start", err)
		}
		if res.ExitCode != 0 || strings.TrimSpace(res.Output) != "ii" {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

var pipSeparators = regexp.MustCompile(`[-_.]+`)

func pipKey(name string) string { return strings.ToLower(pipSeparators.ReplaceAllString(name, "-")) }

// missingPip은 pip list에 없거나 버전이 다른 꾸러미를 찾는다.
func (g *Guest) missingPip(ctx context.Context, specs []string) ([]string, error) {
	res, err := g.Run(ctx, "python3", "-m", "pip", "list", "--format=json", "--disable-pip-version-check")
	if err != nil {
		return nil, fail(CodeInternal, "pip did not start", err)
	}
	have := map[string]string{}
	if res.ExitCode == 0 {
		var rows []struct{ Name, Version string }
		body := res.Stdout
		if body == "" {
			body = res.Output
		}
		// 경고 줄이 섞일 수 있어 JSON 배열 부분만 읽는다.
		if start := strings.Index(body, "["); start >= 0 {
			_ = json.Unmarshal([]byte(body[start:]), &rows)
		}
		for _, r := range rows {
			have[pipKey(r.Name)] = r.Version
		}
	}
	var missing []string
	for _, spec := range specs {
		name, version, _ := strings.Cut(spec, "==")
		if v, ok := have[pipKey(name)]; !ok || (version != "" && v != version) {
			missing = append(missing, spec)
		}
	}
	return missing, nil
}

// missingNpm은 전역 설치 목록에 없거나 버전이 다른 꾸러미를 찾는다.
func (g *Guest) missingNpm(ctx context.Context, specs []string) ([]string, error) {
	res, err := g.Run(ctx, "npm", "ls", "-g", "--depth=0", "--json")
	if err != nil {
		return nil, fail(CodeInternal, "npm did not start", err)
	}
	var tree struct {
		Dependencies map[string]struct{ Version string } `json:"dependencies"`
	}
	body := res.Stdout
	if body == "" {
		body = res.Output
	}
	if start := strings.Index(body, "{"); start >= 0 {
		_ = json.Unmarshal([]byte(body[start:]), &tree)
	}
	var missing []string
	for _, spec := range specs {
		name, version := spec, ""
		if at := strings.LastIndex(spec, "@"); at > 0 {
			name, version = spec[:at], spec[at+1:]
		}
		if d, ok := tree.Dependencies[name]; !ok || (version != "" && d.Version != version) {
			missing = append(missing, spec)
		}
	}
	return missing, nil
}
