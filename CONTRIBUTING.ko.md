<p align="center"><a href="CONTRIBUTING.md">English</a> · <b>한국어</b></p>

# 기여 방법

모든 기여는 MIT 라이선스 조건으로 수락되며, 배포 시에도 동일한 조건이 적용됩니다. [Developer Certificate of Origin](https://developercertificate.org/)에 동의한다는 표시로 각 커밋에 `Signed-off-by: Full Name <email>` 서명을 포함해 주시기 바랍니다. `git commit -s` 옵션을 사용하면 자동으로 추가됩니다.

## 로컬 검사

Go 1.26 환경에서 `gofmt -l cmd internal web`, `go vet ./...`, `go test ./...`를 실행해 주시기 바랍니다. Node.js 24 환경에서는 `npm ci`로 고정된 프런트엔드 의존성을 설치한 뒤 `npm run check`와 `npm run build`를 실행합니다. 관리 콘솔을 변경한 경우에는 `npm run test:admin`도 함께 실행해 주시기 바랍니다. 이미지·게스트·브라우저 테스트 방법은 [로컬 실행](README.ko.md#로컬-실행)을 참고하시기 바랍니다.

## 주석과 문서

코드 주석은 한국어로 작성합니다.

런타임 메시지는 영어로 작성합니다. 모든 Markdown 문서는 기본 영어판(`X.md`)과 한국어판(`X.ko.md`)을 같은 디렉터리에 함께 유지합니다. 문서 첫 줄에 언어 전환 링크를 배치하고 내부 링크는 같은 언어판으로 연결하며, 내용을 수정할 때는 두 언어판을 함께 갱신해 주시기 바랍니다. `LICENSE`는 영어판 하나만 유지합니다.

## 커밋 메시지

- 제목은 `type(scope): summary` 형식을 따르며 끝에 마침표를 붙이지 않습니다.
  - 유형(`type`): `feat`, `fix`, `perf`, `test`, `docs`, `build`, `chore`
  - 범위(`scope`): `web`, `server`, `guest-agent`, `proxy`, `image`, `protocol`, `sdk`, `examples`, `docs`, `ci`, `repo`
- 본문은 변경 사항마다 `- ` 불릿 항목으로 정리하며, 마지막 항목에는 실행한 검증 내역을 기재합니다.
- 메인테이너는 한국어 명사구로 간결하게 작성하고 마지막 항목을 `시험:`으로 시작합니다. 같은 형식의 영어 커밋 메시지도 환영합니다.
