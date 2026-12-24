# Claude Code용 로컬 OTLP 마스킹 프록시

[English](README.md) · **한국어**

Claude Code의 로그·메트릭·트레이스가 OpenTelemetry 수집기로 전송되기 전에 내 컴퓨터에서 민감한 내용을 가립니다.
프롬프트, 답변, 도구 입출력, 파일 경로는 지우고 토큰 수, 비용, 실행 시간, 성공 여부는 남깁니다.

**완전한 익명화는 아닙니다.** 이메일, 사용자·세션 ID, 모델명 등은 그대로 전달될 수 있습니다.
수집기에 어떤 정보가 남는지는 [마스킹 규칙과 전달 범위](docs/masking.kr.md)에서 확인하세요.

## 빠른 시작

[Go 1.27.5](https://go.dev/dl/)와 **압축하지 않은 OTLP/HTTP JSON**을 받는 수집기가 필요합니다.
macOS에서는 Xcode Command Line Tools도 필요합니다. 수집기가 없다면 [외부 전송 없이 토큰 수만 확인](docs/preview.kr.md)할 수도 있습니다.

아래 예시는 로컬 인증서가 없을 때 쓰는 HTTP 설정입니다. 이미 인증서를 발급했다면 [HTTPS 설정](docs/https.kr.md)을 따르세요.

```text
Claude Code → 로컬 프록시(127.0.0.1:4318) → 수집기(예: 127.0.0.1:14318)
```

### 1. 프록시 실행

저장소 루트에서 실행 파일을 빌드하고, 아래 주소를 **실제 수집기의 기본 주소**로 바꿔 실행하세요. `/v1/logs` 같은 경로는 프록시가 붙입니다.
텔레메트리 요청의 인증 헤더는 수집기로 전달하지 않습니다.

```sh
make serve ARGS='--forward-to http://127.0.0.1:14318'
```

`make`만 실행하면 인증서 발급(`make cert`), 서비스 설치(`make install`) 등 모든 명령을 볼 수 있습니다. 옵션은 `ARGS`로 넘깁니다.
상세 문서의 `bin/otel-privacy-proxy <명령> <옵션>`은 `make <명령> ARGS='<옵션>'`과 같습니다. 실행 파일은 `make build`로 만듭니다.

### 2. 테스트 로그로 마스킹 확인

다른 터미널에서 아래 예시를 보내세요. 이 요청은 **수집기까지 전송됩니다**.

```sh
curl --noproxy '*' -i http://127.0.0.1:4318/v1/logs \
  -H 'Content-Type: application/json' \
  -d '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"test message"}}]}]}]}'
```

수집기에서 로그 본문이 `test message` 대신 `[REDACTED]`로 보이는지 확인하세요.
HTTP 2xx만으로는 모든 로그가 저장됐는지 알 수 없습니다. `502`가 나오면 수집기 주소와 실행 상태를 먼저 확인하세요.

### 3. Claude Code 연결

Claude Code의 `settings.json`에서 기존 `env`에 아래 값을 추가하세요. 여기에는 수집기가 아닌 **프록시 주소**를 넣습니다.

```json
{
  "env": {
    "CLAUDE_CODE_ENABLE_TELEMETRY": "1",
    "OTEL_METRICS_EXPORTER": "otlp",
    "OTEL_LOGS_EXPORTER": "otlp",
    "OTEL_EXPORTER_OTLP_PROTOCOL": "http/json",
    "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318"
  }
}
```

트레이스도 보내려면 `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1`과 `OTEL_TRACES_EXPORTER=otlp`를 추가하세요.

**재시작 전에** 로그·메트릭·트레이스별 주소와 프로토콜도 확인하세요.
`OTEL_EXPORTER_OTLP_{LOGS,METRICS,TRACES}_ENDPOINT`와 해당 `_PROTOCOL` 설정은 공통 설정보다 우선합니다. `BETA_TRACING_ENDPOINT` 등으로 프록시를 우회하는 데이터는 가려지지 않습니다.

Claude Code를 다시 시작하고 민감하지 않은 메시지를 보내 수집기에서 로그와 메트릭을 확인하세요.
프록시를 종료하려면 실행한 터미널에서 `Ctrl+C`를 누르세요.

## 상황별 안내

- [macOS에서 로그인 시 자동 실행하고 전송 확인하기](docs/macos.kr.md) · [403 오류 진단](docs/macos.kr.md#본문-없이-403-원인-좁히기)
- [로컬 HTTPS 인증서 설정하기](docs/https.kr.md) · [기존 수집기 도메인 유지하기](docs/https.kr.md#실제-수집기와-같은-도메인-사용) · [브라우저에서 CA 신뢰하기](docs/https.kr.md#브라우저에서-ca-신뢰)
- [마스킹 규칙과 별칭 키 관리](docs/masking.kr.md) · [전달 경로와 오류 응답](docs/masking.kr.md#전달-경로와-오류-응답)
- [외부 전송 없이 토큰 수 확인하기](docs/preview.kr.md)
- [개발 및 테스트 지침](AGENTS.md) · [테스트 표본 재생](testdata/otlp/README.kr.md) · [새 표본 수집](docs/fixtures.kr.md)

## 라이선스

[GNU AGPL v3.0 or later](LICENSE)
