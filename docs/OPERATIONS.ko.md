<p align="center"><a href="OPERATIONS.md">English</a> · <b>한국어</b></p>

# 운영 안내

운영 모드(`sandboxer serve`)의 설치 및 운영 방법을 안내합니다. TLS 구성, 최초 관리자 설정, 호스트 등록, 업스트림 프록시, 백업·복원, 그리고 이미지 배포 시 준수해야 할 GPL 소스 제공 의무를 다룹니다. `sandboxer dev`는 개발 전용이므로 외부에 공개해서는 안 됩니다.

## 구성

| 구성 요소 | 역할 |
| --- | --- |
| `sandboxer serve` | 샌드박스 페이지, 관리 콘솔, Wisp 프록시, 게스트 DNS를 하나로 묶은 정적 바이너리입니다. 기본값은 앞단 프록시가 TLS를 종단하는 것을 전제로 평문 HTTP `127.0.0.1:8080`(페이지)과 `127.0.0.1:8081`(관리 콘솔)에서 수신합니다. `--tls=acme` 또는 `--tls=files` 모드에서는 443·80 포트에서 TLS를 직접 처리합니다. |
| 앞단 리버스 프록시(Caddy, nginx, Traefik 등) | `--tls=proxy`(기본값) 모드에서만 사용합니다. TLS를 종단하고 `8080` 포트로 전달하며, 클라이언트 IP를 전달하고 접근 로그에서 세션 ID를 마스킹합니다. 교차 출처 격리 요구 사항 때문에 `localhost` 외 환경에서는 HTTPS가 필수입니다([TLS](#tls) 참고). |
| 데이터 디렉터리 | `sandboxer.db`(SQLite, WAL 모드), `secret.key`, `software/*.txt` 및 기본 이미지 경로인 `image/` 디렉터리를 보관합니다. |
| 게스트 이미지 | 이미지 디렉터리에 배치하는 `sandboxer-guest-<버전>.erofs`, `chunks.json`, `manifest.json` 파일입니다. 서버 바이너리와 컨테이너 이미지에는 포함되지 않습니다. |

Wisp 프록시와 게스트 DNS는 호스트가 서명한 JWT로 프록시 세션이 생성되기 전까지 차단됩니다. 이미지 디렉터리에 이미지가 없으면 서버는 관리 콘솔만 실행하고 로그에 경고를 남깁니다.

## 설치

### Docker Compose

배포 파일은 `deploy/` 디렉터리에 있습니다. `Dockerfile`(비 root 사용자 `65532`, 셸 없는 단일 정적 바이너리 이미지)과 바로 사용할 수 있는 세 가지 Compose 구성을 제공합니다. 릴리스 태그(`vX.Y.Z`)를 푸시하면 멀티플랫폼(`linux/amd64`, `linux/arm64`) 서버 컨테이너 이미지가 `ghcr.io/lawnect/sandboxer:vX.Y.Z`에 함께 게시됩니다(사전 릴리스가 아니면 `:latest`도 갱신됩니다). 운영 환경의 [TLS 구성](#tls)에 맞는 파일을 선택해 주시기 바랍니다.

| 파일 | 스택 구성 | `--tls` |
| --- | --- | --- |
| `compose.yaml` + `Caddyfile` | Sandboxer 서버 + Caddy (Let's Encrypt) | `proxy` |
| `compose.traefik.yaml` | Sandboxer 서버 + Traefik (Let's Encrypt) | `proxy` |
| `compose.acme.yaml` | Sandboxer 서버 단독 (80·443 포트) | `acme` |

```sh
cd deploy
export SANDBOXER_DOMAIN=sandbox.example.com
docker compose up -d --build                           # 서버 + Caddy
# docker compose -f compose.traefik.yaml up -d --build   # 서버 + Traefik
# docker compose -f compose.acme.yaml up -d --build      # 서버 단독
```

인증서 발급과 서비스 접근을 위해 80번·443번 포트가 인터넷에서 도달 가능해야 합니다. 서버 컨테이너는 읽기 전용 루트 파일시스템과 최소 권한으로 실행되며 `/data` 볼륨만 쓰기 가능합니다. 관리 콘솔은 호스트의 `127.0.0.1:8081`에만 바인딩되며 공개 주소로 노출되지 않습니다. 선택 환경 변수로 `SANDBOXER_PUBLIC_URL`(기본 `https://$SANDBOXER_DOMAIN`), `SANDBOXER_SITE_ADDRESS`(Caddy), `SANDBOXER_HTTP_PORT`, `SANDBOXER_HTTPS_PORT`, `SANDBOXER_ADMIN_PORT`를 지정할 수 있으며, `compose.acme.yaml`에서는 `SANDBOXER_ACME_EMAIL`과 `SANDBOXER_ACME_DIRECTORY`를 추가로 지원합니다.

프록시 스택은 Compose 네트워크 대역과 내부 프록시 IP를 고정하고 서버의 `--trusted-proxies`에 해당 프록시 IP 하나만 허용합니다. 기존 네트워크 대역과 충돌하는 경우 `SANDBOXER_EDGE_SUBNET`(대역), `SANDBOXER_PROXY_IP`(대역 앞쪽 절반의 프록시 IP), `SANDBOXER_EDGE_RANGE`(대역 뒤쪽 절반의 서버 할당 대역)를 함께 변경해 주시기 바랍니다. `compose.acme.yaml`은 컨테이너 내부에서 `8443`·`8080` 포트로 수신하고 Compose가 호스트의 `443`·`80` 포트를 매핑하므로 비 root 서버에 추가 권한을 부여할 필요가 없습니다([1024번 아래 포트](#1024번-아래-포트)).

게스트 이미지를 복사하기 전에 먼저 스택을 한 번 기동합니다. 볼륨이 처음 생성될 때 서버 이미지의 소유자(`65532`)를 자동으로 이어받습니다. 이미지가 없는 동안 서버는 관리 콘솔만 띄우고 Caddy는 페이지 요청에 502를 반환합니다(컨테이너 내부에서 출력되는 비루프백 콘솔 주소 경고는 Compose가 호스트 루프백으로만 공개하므로 정상입니다). 이후 게스트 이미지를 데이터 볼륨에 복사하고 서버를 재시작합니다.

```sh
docker run --rm -v sandboxer_sandboxer-data:/data -v "$PWD/release":/release:ro alpine \
  sh -c 'mkdir -p /data/image && cp /release/sandboxer-guest-*.erofs /release/chunks.json /release/manifest.json /data/image/ && chown -R 65532:65532 /data/image'
docker compose restart sandboxer
```

볼륨 이름은 `<프로젝트>_sandboxer-data` 형식이며 `-p` 옵션을 주지 않으면 프로젝트 이름은 `sandboxer`입니다. 이미지를 배치하기 전에 릴리스 디렉터리에서 `sha256sum -c SHA256SUMS`(전체 파일) 또는 `sha256sum -c image-SHA256SUMS`(이미지 파일만)를 실행해 무결성을 검증해 주시기 바랍니다.

### 실행 파일과 systemd

릴리스에서 `sandboxer-<태그>-linux-amd64.tar.gz`(또는 `-arm64`)를 내려받아 압축을 푼 뒤 `deploy/sandboxer.service`를 설치합니다.

```sh
install -m 0755 sandboxer /usr/local/bin/sandboxer
useradd --system --home-dir /var/lib/sandboxer --shell /usr/sbin/nologin sandboxer
install -m 0644 deploy/sandboxer.service /etc/systemd/system/sandboxer.service   # --public-url 수정
systemctl daemon-reload && systemctl enable --now sandboxer
```

서비스는 `sandboxer` 전용 계정으로 실행되며 `/var/lib/sandboxer` 경로에만 쓰기 권한을 갖고 불필요한 권한·시스템 호출·주소 계열을 제한합니다. 유닛 파일에는 `--tls` 모드별 `ExecStart` 예시 세 개가 포함되어 있으므로 사용할 항목 하나만 남기시기 바랍니다(기본값: `proxy`). 80·443 포트를 직접 여는 `acme`·`files` 모드에서는 하단의 빈 권한 설정 두 줄을 제거하고 `CAP_NET_BIND_SERVICE` 두 줄의 주석을 해제해야 합니다(둘 다 남겨 두면 빈 설정이 권한을 덮어씁니다). 게스트 이미지는 `/var/lib/sandboxer/image`에 배치한 뒤 서비스를 재시작합니다. nginx 구성은 `deploy/nginx.conf.example`을 참고하시기 바랍니다.

### 소스에서 빌드

```sh
npm ci && npm run build
go build -trimpath -tags bundled -o sandboxer ./cmd/sandboxer
```

### 옵션

| 옵션 | 설명 |
| --- | --- |
| `--data-dir` | 필수 항목입니다. SQLite 데이터베이스와 암호화 키 등을 저장합니다. |
| `--public-url` | 필수 항목입니다. 사용자가 접속하는 공개 주소입니다(예: `https://sandbox.example.com`). `/healthz`를 제외한 모든 요청은 `Host`가 일치해야 하며 `POST /sessions`는 `Origin`도 일치해야 합니다. |
| `--proxy-id` | 호스트 JWT의 `aud` 클레임 기대값입니다(기본값: 공개 주소의 호스트 이름). |
| `--tls` | TLS 종단 방식입니다(`proxy`, `acme`, `files` 중 선택, 기본값: `proxy`). [TLS](#tls) 절을 참고하시기 바랍니다. 다른 방식의 전용 옵션을 함께 지정하면 시작 시 거절됩니다. |
| `--listen` | `proxy` 전용 옵션입니다. 앞단 프록시 뒤에서 수신할 주소입니다(기본값: `127.0.0.1:8080`). |
| `--trusted-proxies` | `proxy` 전용 옵션입니다. `X-Forwarded-For`·`X-Forwarded-Proto`를 신뢰할 프록시 IP/CIDR 목록입니다(쉼표 구분, 기본값: 루프백만 허용). |
| `--https-listen`, `--http-listen` | `acme`·`files` 전용 옵션입니다. HTTPS 주소(기본 `:443`)와 HTTP 주소(기본 `:80`, 빈 값이면 비활성화)를 지정합니다. |
| `--acme-email`, `--acme-directory`, `--acme-ca-file` | `acme` 전용 옵션입니다. CA 연락 이메일, ACME 디렉터리 URL(기본 Let's Encrypt 운영), 사설 ACME 서버용 CA PEM 파일 경로를 지정합니다. |
| `--tls-cert`, `--tls-key` | `files` 전용 옵션입니다. PEM 형식 인증서 체인과 개인 키 경로입니다. 파일 내용이 변경되면 자동으로 다시 로드합니다. |
| `--image-dir` | 게스트 이미지 디렉터리입니다(기본값: `<data-dir>/image`). |
| `--admin-listen`, `--admin-host`, `--builder`, `--builder-dir` | [관리 콘솔 안내](ADMIN.ko.md)의 설명과 동일합니다. |

`sandboxer healthcheck [--url http://127.0.0.1:8080/healthz]` 명령은 서버가 정상 응답하면 종료 코드 `0`을 반환하며 컨테이너 헬스체크에 사용됩니다.

## TLS

브라우저는 `localhost`를 제외한 모든 환경에서 HTTPS 페이지에만 교차 출처 격리(COOP/COEP)를 허용합니다. 따라서 모든 운영 배포에는 TLS 종단 지점이 필요하며 `--tls` 옵션으로 방식을 지정합니다.

| 운영 환경 | `--tls` 값 | 인증서 관리 | 수신 포트 |
| --- | --- | --- | --- |
| 앞단 장비 없이 서버 단독 노출 | `--tls=acme` | 서버가 Let's Encrypt(또는 지정 ACME CA)에서 자동 발급·갱신 | `:443` HTTPS, `:80` 리디렉션·ACME |
| 기존 리버스 프록시 또는 L7 로드 밸런서 사용(Caddy, nginx, Traefik 등) | `--tls=proxy`(기본) | 앞단 프록시에서 관리 | `--listen` 평문 HTTP(프록시만 접근) |
| 사설 CA 기반 폐쇄망 | `--tls=files` | 관리자가 인증서·키 파일 제공 | `:443` HTTPS, `:80` 리디렉션 |

`acme`와 `files` 모드에서는 `--public-url`이 반드시 `https://`여야 하며, 서버는 등록된 호스트 이름에만 응답합니다. 전달 헤더를 신뢰하지 않으므로 클라이언트가 접속 IP나 프로토콜을 위조할 수 없습니다.

### 리버스 프록시 뒤 (`--tls=proxy`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.example.com \
  --listen 127.0.0.1:8080 --trusted-proxies 127.0.0.1
```

리버스 프록시 뒤에서는 TCP 상대 주소가 프록시이므로, 서버는 `X-Forwarded-For`에서 실제 클라이언트 IP를 읽고 `X-Forwarded-Proto`에서 HTTPS 여부를 확인합니다. 단, 연결이 `--trusted-proxies`(기본값: 루프백) 목록에 등록된 주소에서 온 경우에만 해당 헤더를 신뢰합니다. 판별된 실제 IP는 접근 로그(`ip=`, 신뢰 프록시 경유 시 `proxy=` 추가), 관리 콘솔의 로그인 속도 제한 및 감사 로그, 그리고 관리 콘솔 세션 쿠키의 `Secure` 속성에 반영됩니다.

- 서버 앞단의 모든 프록시 IP 또는 CIDR을 쉼표로 구분해 지정합니다(예: `--trusted-proxies 10.0.0.5,192.168.1.5`). 다단계 프록시(CDN·로드 밸런서·프록시) 구성에서는 `X-Forwarded-For`를 오른쪽부터 탐색해 신뢰 프록시를 건너뛴 첫 번째 주소를 클라이언트로 판별합니다. `Forwarded`(RFC 7239) 헤더는 `X-Forwarded-For`·`X-Forwarded-Proto`가 모두 없을 때만 가장 오른쪽 단계를 읽습니다. 잘못된 형식이나 호스트 비트가 남은 CIDR(`10.1.2.3/8` 등)은 시작 시 거절됩니다.
- 신뢰 목록에는 반드시 프록시 주소만 포함해야 하며 일반 사용자 대역은 넣지 마시기 바랍니다. 사용자 주소가 신뢰 범위에 포함되면 클라이언트가 위조한 헤더 값을 실제 IP로 오인할 수 있습니다. 지나치게 넓은 대역(IPv4 `/8` 이상 또는 IPv6 `/48` 초과)을 지정하면 시작 시 경고가 기록됩니다.
- 앞단 프록시는 클라이언트가 보낸 전달 헤더를 신뢰하지 말고 덮어써야 합니다. Caddy와 Traefik은 기본적으로 이를 처리하며, nginx는 `deploy/nginx.conf.example`처럼 명시적으로 설정해 주시기 바랍니다.
- 페이지 수신 포트는 프록시만 접근할 수 있도록 루프백이나 사설망에만 바인딩해야 합니다.
- `--public-url`이 `https://`인데 신뢰 프록시의 요청이 HTTPS로 표시되지 않으면 서버가 원인을 한 번 경고합니다. 공개 주소가 `https://`이면 HSTS 헤더가 항상 추가됩니다.

이 방식에 대한 구성 예시는 `deploy/compose.yaml`, `deploy/compose.traefik.yaml`, `deploy/Caddyfile`, `deploy/nginx.conf.example`에서 확인하실 수 있습니다.

### 서버 직접 ACME 발급 (`--tls=acme`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.example.com \
  --tls acme --acme-email admin@example.com
```

서버는 시작 시 첫 요청을 받기 전에 공개 호스트 이름(및 `--admin-host` 이름)의 인증서를 Let's Encrypt에서 발급받고 만료 전 자동 갱신합니다. 허용되지 않은 호스트 이름의 요청은 CA에 질의하지 않고 즉시 거부합니다. `--tls=acme`를 사용하면 해당 CA의 이용 약관(Let's Encrypt 구독자 계약)에 동의하는 것으로 간주되므로 사전에 약관을 확인해 주시기 바랍니다. 인증서 발급을 위해서는 이 서버를 가리키는 공개 DNS 레코드가 필요합니다.

- **포트**: `:443`은 HTTPS와 TLS-ALPN-01 검증을, `:80`은 HTTP-01 검증·`/healthz`·HTTPS(`308`) 리디렉션을 처리합니다. 두 포트 모두 외부에서 접근 가능해야 하며, CA는 다양한 출처에서 검증을 수행하므로 앞단에 IP 허용 목록을 두면 발급·갱신이 실패할 수 있습니다.
- **저장 경로**: ACME 계정 키와 인증서는 `<data-dir>/acme`(권한 `0700`)에 저장됩니다. `secret.key`와 동일한 수준의 기밀 데이터이므로 백업에 포함하고 외부에 노출되지 않도록 관리해 주시기 바랍니다. 다른 `--acme-directory`를 지정하면 `<data-dir>/acme-<8자>` 디렉터리에 분리 저장됩니다.
- **발급 한도**: Let's Encrypt에는 중복 인증서 및 시간당 실패 한도가 있습니다. 테스트 중에는 아래와 같이 스테이징 CA를 사용해 주시기 바랍니다.

  ```sh
  --acme-directory https://acme-staging-v02.api.letsencrypt.org/directory
  ```

  운영 전환 시 이 옵션을 제거하면 스테이징과 별도 디렉터리를 사용하므로 운영 인증서를 새로 발급받습니다.
- **사설 ACME CA**: `--acme-directory`에 임의의 `https://` ACME 디렉터리 URL을 지정할 수 있으며(평문 `http://`는 루프백 테스트 서버 전용), 디렉터리 서버 인증서가 사설 CA 서명인 경우 `--acme-ca-file`로 CA 인증서를 지정합니다.
- 관리 콘솔 설정은 [관리 콘솔의 TLS](#관리-콘솔의-tls) 절을 참고하시기 바랍니다.

### 인증서 파일 직접 지정 (`--tls=files`)

```sh
sandboxer serve --data-dir /var/lib/sandboxer --public-url https://sandbox.corp.example \
  --tls files --tls-cert /etc/sandboxer/tls/fullchain.pem --tls-key /etc/sandboxer/tls/privkey.pem
```

사내 CA에서 발급한 인증서를 사용하는 폐쇄망 환경에 적합합니다. 수신 포트는 `acme` 모드와 동일하며 `:80`은 HTTPS 리디렉션만 수행합니다.

- 인증서는 공개 호스트 이름을 포함해야 하며 유효 기간 내여야 합니다. 조건을 충족하지 않으면 서버가 원인을 기록하고 시작을 중단합니다.
- **자동 갱신**: 인증서와 키 파일을 교체하면(새 파일 또는 심볼릭 링크 변경) 서버가 1분마다 내용을 확인해 재시작 없이 새 인증서를 반영합니다. 새 파일이 손상되었거나 만료되었거나 호스트 이름이 맞지 않으면 기존 인증서를 유지하고 경고를 남깁니다. 만료 2주 이내인 인증서는 하루에 한 번 경고를 기록합니다.
- 두 파일은 `sandboxer` 계정이 읽을 수 있어야 하며 개인 키는 비공개 권한으로 보호해야 합니다. 클라이언트 브라우저에는 해당 사내 CA 인증서가 신뢰 루트로 등록되어 있어야 합니다.

### 1024번 아래 포트

443·80번 포트는 특권 포트이지만 서버는 비 root 계정(컨테이너에서는 UID `65532`)으로 실행됩니다. 아래 방법 중 하나를 선택하면 불필요한 권한을 남기지 않고 포트를 열 수 있습니다.

- **systemd**: 유닛 파일에 `AmbientCapabilities=CAP_NET_BIND_SERVICE`와 `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`를 설정합니다. `deploy/sandboxer.service`에서 빈 권한 두 줄을 삭제하고 아래 두 줄의 주석을 해제하시면 됩니다.
- **Docker 포트 매핑 (권장)**: 컨테이너는 `8443`·`8080` 같은 비특권 포트에서 수신하고 Compose가 호스트의 `443`·`80`을 매핑합니다(`ports: ["443:8443", "80:8080"]`, `--https-listen=0.0.0.0:8443 --http-listen=0.0.0.0:8080`). `compose.acme.yaml`이 이 방식을 사용합니다.
- **Docker 컨테이너 내부 443·80 직접 바인딩**: Docker 기본 설정은 `net.ipv4.ip_unprivileged_port_start=0`이므로 `cap_drop: [ALL]` 상태에서도 `:443`·`:80`을 열 수 있습니다. 해당 sysctl 값이 올라간 런타임에서는 `permission denied` 오류가 발생하며, 이 경우 `cap_add: [NET_BIND_SERVICE]`만으로는 비 root 계정 바인딩이 해결되지 않으므로 포트 매핑 방식이나 `sysctls: {net.ipv4.ip_unprivileged_port_start: 0}` 설정을 사용해 주시기 바랍니다.

낮은 포트 바인딩이 `permission denied`로 실패하면 오류 메시지에서도 위 해결 방법을 안내합니다.

### 관리 콘솔의 TLS

관리 콘솔은 기본적으로 `127.0.0.1:8081` 평문 HTTP로 동작하며 SSH 포트 포워딩을 통해 접속합니다([첫 관리자](#첫-관리자)). `acme` 또는 `files` 모드에서 `--admin-listen`을 비루프백 주소로 변경하면 콘솔도 동일한 인증서로 HTTPS를 제공하며, 접속할 도메인은 `--admin-host`에 등록합니다. 이때 IP 주소나 SSH 터널(`https://localhost:8081/`)로 접속하면 공개 도메인용 인증서가 제시되어 이름 불일치 경고가 표시되는데 이는 정상 동작입니다. `proxy` 모드에서 콘솔은 평문 HTTP로 동작하며 Compose 예시처럼 외부에 공개하지 않습니다.

### 기타 리버스 프록시 점검표

`deploy/` 예시에 없는 리버스 프록시를 사용하실 경우 다음 7가지 항목을 반드시 확인해 주시기 바랍니다(`deploy/`의 Caddy·nginx·Traefik 설정은 모두 충족합니다).

1. **WebSocket 업그레이드**: `Upgrade` 및 `Connection` 헤더를 전달해야 합니다(Wisp 경로 `/wisp/<id>/` 등). nginx는 `proxy_http_version 1.1`과 두 헤더 설정이 필요하며 Caddy와 Traefik은 기본 지원합니다.
2. **`Host` 헤더 보존**: 서버는 공개 URL의 호스트에만 응답하므로 `Host`를 업스트림 이름으로 덮어쓰면 `403` 오류가 발생합니다.
3. **클라이언트 IP·프로토콜 전달**: `X-Forwarded-For`와 `X-Forwarded-Proto: https`를 설정하고 해당 프록시를 `--trusted-proxies`에 등록해야 합니다.
4. **장기 연결 타임아웃**: Wisp 연결은 세션 동안 유지되므로 읽기·쓰기 타임아웃을 1시간 이상으로 늘리고(nginx `proxy_read_timeout`, `proxy_send_timeout`), 전체 요청 시간 상한을 비활성화해야 합니다(Traefik의 `respondingTimeouts.readTimeout`은 `0`으로 설정).
5. **응답 버퍼링 비활성화**: 스트림 지연을 막기 위해 업스트림 버퍼링을 꺼야 합니다(nginx `proxy_buffering off`, Caddy `flush_interval -1`).
6. **로그 내 세션 ID 마스킹**: 접근 로그에서 `/wisp/<id>`를 마스킹하고 오류 로그에 요청 줄이 기록되지 않도록 설정해 주시기 바랍니다([로그](#로그)).
7. **HTTP 버전**: 브라우저–프록시 구간은 HTTP/2·HTTP/3을 사용할 수 있으며, 프록시–Sandboxer 서버 구간은 HTTP/1.1로 통신합니다.

## 첫 관리자

최초 시작 시 서버가 일회용 설정 코드를 `<data-dir>/setup-code` 파일에 생성하며, 로그에는 파일 경로만 남고 코드는 출력되지 않습니다. 콘솔은 루프백에서만 열리므로 SSH 포트 포워딩으로 접속합니다.

```sh
ssh -L 8081:127.0.0.1:8081 user@server
```

브라우저에서 `http://127.0.0.1:8081/`(`acme`·`files` 모드에서 비루프백 주소로 변경한 경우 `https://`)을 열고 코드를 붙여 넣어 첫 관리자의 이름과 12자 이상 비밀번호를 설정합니다. Docker 환경에서는 아래 명령으로 볼륨 안의 설정 코드를 확인할 수 있습니다.

```sh
docker run --rm -v sandboxer_sandboxer-data:/data:ro alpine cat /data/setup-code
```

세부 기능은 [관리 콘솔 안내](ADMIN.ko.md)를 참고해 주시기 바랍니다.

## 호스트 등록

호스트는 샌드박스를 연동하는 외부 애플리케이션입니다. 관리 콘솔의 **호스트** 메뉴에서 호스트 ID(소문자·숫자·하이픈), 이름, 정확한 `https://` 허용 출처, **인증 URL**(authorize 경로)과 `wss://` **WebSocket URL**(모두 허용 출처에 속해야 함), 그리고 하나 이상의 서명 공개 키(Ed25519 또는 P-256, JWK/PEM, 고유 `kid`)를 등록합니다.

샌드박스 페이지는 서버에서 호스트의 표시 이름과 두 주소를 조회하며, 서버는 활성화된 호스트의 WebSocket 출처로만 연결을 허용합니다. 호스트 연동 규격은 [호스트 프로토콜](../protocol/HOST.ko.md)과 [SDK](../sdk/README.ko.md)를 참고해 주시기 바랍니다. 호스트 설정 변경은 즉시 반영되며, 호스트를 비활성화·삭제하거나 공개 키를 제거하면 해당 키로 열린 Wisp 연결이 즉시 종료됩니다.

호스트는 사용자마다 단기 JWT를 서명해 발급하고, 샌드박스 페이지가 이를 서버에 제출해 프록시 세션으로 교환합니다. 프록시 서버는 호스트를 직접 호출하지 않습니다.

| 헤더·클레임 | 요구 조건 |
| --- | --- |
| `alg` | `EdDSA`(Ed25519) 또는 `ES256`(원시 `R‖S` 서명)만 허용합니다. `none`, HMAC, RSA 등은 모두 거절하며 등록된 키의 알고리즘과 일치해야 합니다. |
| `kid` | 호스트에 등록된 공개 키 ID입니다. 키는 항상 콘솔 저장소에서 조회하며 `jwk`, `jku`, `x5u`, `x5c`, `x5t`, `crit`, `zip` 헤더가 포함된 토큰은 거절합니다. |
| `iss` | 등록되고 활성화된 호스트 ID여야 합니다. |
| `aud` | 이 프록시 서버의 ID(`--proxy-id`)여야 합니다. |
| `sub`, `sid` | 호스트가 지정하는 불투명한 문자열입니다. |
| `iat`, `exp` | NumericDate 형식입니다. 토큰 수명은 최대 10분이며 시계 오차는 30초까지 허용합니다. 수 분 이내로 짧게 발급하는 것을 권장합니다. |
| `jti` | 8자 이상의 고유 식별자입니다. 동일 `jti`는 해당 토큰이 만료될 때까지 재사용할 수 없습니다. |

```text
POST /sessions        Origin: <공개 주소의 출처>   Content-Type: application/json
{"token": "<jwt>"}                            -> 201 {"session": "<id>", "expiresAt": "...", "expiresIn": 299}
{"token": "<새 jwt>", "session": "<id>"}       -> 200 같은 세션, 만료 시각 연장
```

세션 ID는 무작위 43자 문자열입니다. 페이지는 `wss://<공개 호스트>/wisp/<id>/`로 단일 연결을 열고(동일 세션 중복 연결은 `409`), 게스트 DNS 요청(`GET /dns`) 시 `X-Sandboxer-Session` 헤더에 세션 ID를 담아 보냅니다. 연장 없이 만료되거나 호스트가 비활성화되면 서버는 종료 코드 `1008`과 함께 `proxy session expired` 또는 `proxy session revoked` 사유로 연결을 닫습니다. 거절 응답에는 짧은 오류 코드(`invalid_token`, `expired`, `replayed`, `forbidden_origin` 등)만 반환하고, 실제 원인은 토큰 본문 없이 서버 로그에 기록합니다.

테스트용 JWT 서명 도구는 `internal/session/sessiontest` 패키지에서 제공합니다.

## 상위 프록시(Squid)

관리 콘솔의 **네트워크** 화면에서 업스트림 HTTP 프록시 주소(`http://squid.internal:3128`)와 Basic 인증 정보(선택)를 설정할 수 있습니다. 비밀번호는 암호화해 저장되며 브라우저로 반환되지 않습니다. 변경 사항은 서버 재시작 없이 새 연결부터 즉시 적용됩니다.

동작 방식은 다음과 같습니다.

- 프록시와 통신하는 주체는 게스트가 아니라 Sandboxer 서버입니다. 각 Wisp 스트림마다 서버가 업스트림 프록시에 `CONNECT host:port` 요청을 보내며, 게스트 환경 변수·명령줄·파일에는 프록시 주소나 인증 정보가 전혀 노출되지 않습니다.
- **폐쇄망 이름 해석**: 업스트림 프록시 모드에서는 서버가 DNS를 직접 해석하지 않습니다. 게스트의 DNS 질의에는 가상 대역(`198.18.0.0/15`) 주소를 응답하고, 페이지가 이를 원래 도메인 이름으로 복원해 Wisp `CONNECT`에 **도메인 이름**을 전달하면 업스트림 프록시가 해석합니다. 숫자 IP 목적지는 기존 차단 대역 규칙으로 검증하며, 도메인 이름은 단일 라벨·`localhost`·`local`·`localdomain`·`internal`·`intranet`·`lan`·`home.arpa`·`in-addr.arpa`·`ip6.arpa`·`onion`·숫자/`0x` 끝 라벨(위장 IPv4)을 서버에서 먼저 거절합니다. 나머지 접근 제어는 업스트림 프록시 ACL이 담당합니다.
- **80번 포트**: Squid 기본 설정은 443 외 포트의 `CONNECT`를 차단하므로, 서버가 80번 포트의 평문 HTTP 요청을 직접 파싱해 절대 URI와 `Proxy-Authorization` 헤더를 갖춘 프록시 형식으로 변환해 전달합니다(keep-alive 후속 요청 포함). `Host` 헤더는 검증된 목적지 호스트로 교체됩니다.
- **기타 포트**: `CONNECT` 터널로 전달합니다. ACL 거절(`403 Forbidden`)이나 프록시 인증 오류(`407`)가 발생하면 원인을 서버 로그에 기록하고 스트림을 닫습니다(`407` 응답은 게스트로 전달되지 않습니다).
- SSH 기반 `git` 같은 비 HTTP 트래픽은 HTTP 프록시를 통과할 수 없습니다.

기본 `squid.conf` 구성 그대로 평문 HTTP와 HTTPS가 모두 동작하며 `CONNECT`는 443 포트로 제한된 상태를 유지할 수 있습니다. Basic 인증에는 `auth_param basic program /usr/lib/squid/basic_ncsa_auth <파일>`과 `apr1` 해시(`openssl passwd -apr1`)를 사용해 주시기 바랍니다(이 도우미는 `{SHA}` 해시를 지원하지 않습니다).

## 차단과 한도

직접 연결 모드에서 서버는 도메인을 한 번만 조회해 모든 응답 주소를 검증한 뒤 검증된 IP로만 직접 연결하므로 DNS 재바인딩을 차단합니다. 관리 콘솔에서도 해제할 수 없는 영구 차단 대상은 루프백, 사설망, 링크 로컬, ULA, `0.0.0.0/8`, `100.64.0.0/10`, `198.18.0.0/15`, 멀티캐스트·예약 대역, 이들의 IPv4-mapped·NAT64·6to4·Teredo 변환 주소, 클라우드 메타데이터 주소, 그리고 서버 자신의 네트워크 인터페이스 주소(실행 중 주기 갱신)입니다.

관리 콘솔에서는 추가 차단 대역, 허용 대상 포트(기본 80·443), 세션별 연결 한도(기본 동시 연결 32개, 초당 신규 연결 50건)를 설정할 수 있습니다. UDP는 차단됩니다. 연결 거절·한도 초과·조기 종료는 페이로드 없이 사유·목적지·마스킹된 세션 식별자만 한 줄로 로그에 기록됩니다.

## 로그

요청 로그의 경로와 쿼리 문자열에 포함된 세션 ID 및 토큰은 `[session]`으로 마스킹되며, 클라이언트 IP는 `ip=`로(신뢰 프록시 경유 시 `proxy=` 추가) 기록됩니다. `deploy/`의 Caddy(`Caddyfile`), nginx(`nginx.conf.example`), Traefik(`compose.traefik.yaml`, 접근 로그에서 경로 제외) 설정도 동일하게 세션 ID가 남지 않도록 구성되어 있습니다. nginx 오류 로그에 요청 줄이 남지 않도록 예시에서는 로그 레벨을 `crit`로 제한했습니다. 다른 프록시를 사용하실 경우 접근·오류·디버그 로그에 `/wisp/<id>`가 기록되지 않는지 반드시 점검해 주시기 바랍니다.

## 백업과 복원

데이터 디렉터리 전체를 백업해 주시기 바랍니다. `sandboxer.db`(실행 중에는 `-wal`, `-shm` 포함)와 `secret.key`를 반드시 함께 백업해야 하며, `--tls=acme` 모드에서는 계정 키와 인증서가 보관된 `acme*` 디렉터리도 포함해야 합니다(`acme*`가 누락되면 인증서를 새로 주문해 CA 발급 한도를 소모하게 되며, `secret.key`가 없으면 암호화된 업스트림 프록시 비밀번호와 SSO 클라이언트 시크릿을 복호화할 수 없습니다). 일관된 스냅샷을 얻기 위해 서버를 중지한 뒤 백업하는 것을 권장합니다.

```sh
docker compose stop sandboxer
docker run --rm -v sandboxer_sandboxer-data:/data:ro -v "$PWD":/backup alpine tar czf /backup/sandboxer-data.tgz -C /data .
docker compose start sandboxer
```

복원할 때는 빈 볼륨에 압축을 풀고 소유자를 `65532:65532`로 맞춘 뒤 서버를 시작하면 관리자 계정과 모든 설정이 그대로 복원됩니다. 백업 아카이브에는 관리자 비밀번호 해시, 암호화된 프록시·SSO 시크릿, ACME 개인 키가 포함되어 있으므로 `secret.key`와 동일한 보안 수준으로 보관해 주시기 바랍니다.

## 외부 IP 경고

게스트의 아웃바운드 트래픽은 프록시 서버의 외부 IP(업스트림 프록시 사용 시 해당 프록시 IP)로 나갑니다. 이 IP를 신뢰해 허용 목록에 등록한 외부 서비스(사내 IP 허용 목록, 내부 관리 페이지, 메일 릴레이 등)는 AI 에이전트의 요청을 귀사의 요청으로 인식할 수 있습니다. 따라서 프록시에는 전용 외부 IP를 할당하고 어떠한 IP 기반 허용 목록에도 등록하지 마시기 바랍니다.

## 소스 제공 의무(GPL)

게스트 이미지에는 Linux 커널과 BusyBox 등 GPL-2.0 바이너리가 포함되어 있으므로, 이미지를 외부에 배포하는 주체는 GPL 소스 제공 의무를 준수해야 합니다. 모든 릴리스에는 대응 소스 아카이브가 함께 제공됩니다.

- `sandboxer-source-<태그>.tar.gz`: 이미지 빌드 레시피를 포함한 해당 태그의 전체 저장소 소스입니다.
- `sandboxer-sources-upstream-<태그>.tar.gz`: 고정 버전의 Linux, BusyBox, unkernel 소스 및 색인입니다.
- `sandboxer-sources-debian-<태그>.tar.part-*`: 이미지에 설치된 정확한 버전의 Debian 소스 패키지입니다(1.8 GiB 분할 파일, `cat sandboxer-sources-debian-<태그>.tar.part-* | tar -x`로 복원).

배포하는 이미지와 함께 이 파일들을 보관해 주시기 바랍니다. 이미지를 제3자에게 전달할 때는 대응 소스 파일을 함께 제공하거나 최소 3년간 유효한 서면 제공 약정을 제공해야 합니다. 폐쇄망 환경에서는 공개 사이트 링크만으로 동등한 접근을 보장할 수 없으므로 아카이브 파일을 직접 반입하시기 바랍니다.

## 점검

```sh
go test -race ./...
SANDBOXER_SQUID_TEST=1 go test ./internal/proxy -run Squid -v   # Docker 필요
npm run check && npm run build
govulncheck ./... && npm audit --omit=dev
```
