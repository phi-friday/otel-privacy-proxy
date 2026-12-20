# otel-privacy-proxy 작업 지침

Claude Code가 보낸 OTLP/HTTP JSON을 로컬에서 마스킹한 뒤 수집기로 전달하는 Bun·TypeScript 프로젝트다.
사용자가 처음 실행할 때 필요한 명령은 [README](README.kr.md)에, 설정별 상세 절차는 `docs/`에 둔다. 문서는 한국어로 작성한다.

## 개발 환경과 검증

저장소 루트에서 Bun 1.4.5와 OpenSSL 3 이상을 사용한다. 실행만 할 때는 의존성 설치가 필요 없지만 개발 도구는 설치해야 한다.

```sh
bun install --frozen-lockfile
bun run check
```

- 개발 중에는 변경한 모듈 옆의 테스트부터 실행한다. 예: `bun test src/otlp.test.ts`.
- 마무리할 때 `bun run check`로 `format:check` → `typecheck` → `lint` → `test`를 검증한다. 타입 기반 Oxlint는 경고도 실패로 처리한다. `bun run format`은 저장소 전체를 다시 쓰므로 부분 수정에는 `bunx --no-install oxfmt --write <파일>`을 쓴다.
- `bun run test`는 `bun:test`를 최대 4개 워커로 실행한다. 파일 안의 테스트도 기본적으로 동시 실행하며 제한은 테스트당 5초다. `src/service.test.ts`의 macOS CLI 검사는 동기 하위 프로세스가 디버그 소켓 처리를 막지 않도록 순차 실행한다.
- 직접 의존성은 정확한 버전으로 고정하고 `package.json`과 `bun.lock`을 함께 변경한다. [bunfig.toml](bunfig.toml)의 최소 배포 경과 시간(72시간)과 텔레메트리 비활성화 설정을 유지한다.

## 변경할 곳

- [src/server.ts](src/server.ts): CLI 인자, 루프백 수신, TLS, DNS, OTLP 전달과 `/preview` 라우팅. 인자 없이 `bun run start`를 실행하면 미리보기만 가능하다. 전달 예시: `bun run start --forward-to http://127.0.0.1:14318`.
- [src/otlp.ts](src/otlp.ts): 전달용 `maskExport`와 미리보기용 `tokenCounts`. 고정 별칭과 키 파일 검증은 [src/aliases.ts](src/aliases.ts)가 담당한다.
- [service.sh](service.sh) → [src/service.ts](src/service.ts): macOS 관리 명령. 서비스 등록은 [src/launchd.ts](src/launchd.ts), 소켓 인계는 [src/activation.ts](src/activation.ts), 운영 로그와 디버그 구독은 [src/monitor.ts](src/monitor.ts)에서 다룬다.
- [src/capture.ts](src/capture.ts): 기존 서비스의 마스킹 후 표본만 선별한다. Claude Code를 실행하거나 프록시 설정을 바꾸지 않는다. [표본별 검증 항목과 재생 방법](testdata/otlp/README.kr.md)을 먼저 읽는다.

## 개인정보 보호와 테스트 경계

- [마스킹 규칙](docs/masking.kr.md)을 변경할 때는 가려야 할 값과 보존할 계측값을 모두 검사한다. 미등록 속성값은 기본적으로 가리고, 도구 입력처럼 본문 전체가 민감한 경우 내부 키도 남기지 않는다. 기대값을 프록시 출력에서 복사하지 않는다.
- 전달 요청의 원문이나 인증 헤더를 수집기·콘솔·운영 로그에 노출하지 않는다. `/preview`는 전달 모드에서도 외부로 보내지 않는다. `--log-preview`는 합성 데이터에만 사용한다.
- 원본 JSON, 실제 식별자, 디버그 기록, 개인키와 `alias.key`를 저장소에 넣지 않는다. 표본 파일명과 테스트 이름은 수집 환경이 아니라 검증할 동작을 기준으로 짓는다. 전송 실패는 먼저 [헤더 유무와 상태 코드](docs/macos.kr.md#본문-없이-403-원인-좁히기)로 진단한다. 마스킹된 본문에도 식별자가 남을 수 있다.
- 테스트는 임시 홈과 루프백 포트, 임시 인증서, 모의 DNS와 로컬 수집기를 사용한다. 종료 시 서버를 닫고 임시 자원을 정리한다. 실제 계정 호출, 외부 전송, `/etc/hosts` 변경이나 시스템 서비스 설치를 자동 검증에 사용하지 않는다.
- macOS에서는 임시 TCP 소켓 인계와 HTTPS·디버그를 검사하고, 관리 명령에는 대체 `sudo`·`launchctl`·`log`를 쓴다. 실제 443 등록, 관리자 인증, 재부팅은 자동 테스트로 확인할 수 없다. 필요하면 [macOS 검증 절차](docs/macos.kr.md#https-443-소켓-활성화)를 안내한다.
