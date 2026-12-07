<p align="center"><a href="README.md">English</a> · <b>한국어</b></p>

# 호스트 프로토콜

[`HOST.ko.md`](HOST.ko.md)는 공개 호스트 프로토콜(v1)의 규격 문서입니다. 호스트 애플리케이션과 샌드박스 페이지가 세션을 시작하고, 명령·파일·브라우저 작업을 실행하며, 사용자와 제어권을 나누고 네트워크를 여는 방법을 정의합니다. [`host.v1.schema.json`](host.v1.schema.json)은 모든 메시지의 JSON Schema이며, [`host.v1.ts`](host.v1.ts)는 동일한 메시지 정의와 검증 로직을 TypeScript로 작성한 파일로 샌드박스 페이지와 참고 [SDK](../sdk/README.ko.md)가 공유합니다. 자동화 테스트가 스키마와 TypeScript 정의의 일치 여부를 검증합니다. 실제 동작은 [최소 호스트](../examples/minimal-host/README.ko.md)에서 직접 확인하실 수 있습니다.

[`GUEST-AGENT.ko.md`](GUEST-AGENT.ko.md)와 [`guest-agent.v1.schema.json`](guest-agent.v1.schema.json)은 샌드박스 페이지와 게스트 에이전트 데몬 사이의 내부 프로토콜을 설명합니다. 이는 호스트 프로토콜이 아니므로 호스트 애플리케이션에서 사용하지 않으며, 릴리스마다 변경될 수 있습니다.
