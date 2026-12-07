# syntax=docker/dockerfile:1
# 서버 단일 바이너리 이미지다. 저장소 루트를 컨텍스트로 빌드한다.
#   docker build -f deploy/Dockerfile -t sandboxer:local .
# 게스트 이미지(.erofs)는 이 이미지에 들어 있지 않다. 데이터 볼륨의 image/ 폴더에 둔다(docs/OPERATIONS.md).
# 모든 베이스 이미지는 태그와 멀티플랫폼 인덱스 다이제스트로 함께 고정해 같은 태그를 다시 빌드해도 내용이 바뀌지 않게 한다.

# 1단계: 페이지 빌드. 빌드한 파일은 서버 바이너리에 내장된다.
FROM node:24-bookworm-slim@sha256:f3690d9da7fcdea20facb2f14f08cbd0f6e442164d8b4bae44f11e850597b48f AS web
WORKDIR /src
COPY package.json package-lock.json ./
COPY sdk/package.json sdk/package.json
COPY examples/minimal-host/package.json examples/minimal-host/package.json
RUN npm ci
COPY . .
RUN npm run check && npm run build

# 2단계: 서버 빌드. 순수 Go(CGO 없음)라 정적 바이너리가 나온다.
# Go 버전 태그는 go.mod의 toolchain 줄과 같게 유지한다(CI 워크플로가 일치 여부를 검사한다).
FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
# 릴리스 버전("v" 제외). 게시 워크플로가 태그에서 넘긴다.
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web/bundled.go web/development.go web/
COPY --from=web /src/web/dist web/dist
RUN CGO_ENABLED=0 go build -tags bundled -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/sandboxer ./cmd/sandboxer
# 데이터 폴더는 비 root 사용자(65532) 소유로 미리 만들어 둔다. 이름 있는 볼륨은 첫 사용 때 이 소유권을 이어받는다.
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 700 /out/data

# 3단계: 실행 이미지. 셸도 패키지 관리자도 없다.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/sandboxer /usr/local/bin/sandboxer
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
WORKDIR /data
VOLUME /data
# 8080은 샌드박스 페이지(--tls=proxy의 평문, 앞단 프록시용. --tls=acme·files에서는 80번 리스너를 8080에 연다), 8081은 관리 콘솔, 8443은 --tls=acme·files의 HTTPS다(compose.acme.yaml).
# 관리 콘솔은 앞단 프록시나 내부 망에서만 닿게 한다.
EXPOSE 8080 8081 8443
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/sandboxer", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/sandboxer"]
CMD ["serve", "--data-dir=/data", "--listen=0.0.0.0:8080", "--admin-listen=0.0.0.0:8081"]
