# 외부 전송 없이 토큰 수 확인하기

[English](preview.md) · **한국어**

`POST /preview`는 요청 한 건의 `claude_code.token.usage`를 종류별로 합산합니다.
**마스킹된 본문을 보여 주는 기능은 아닙니다.** 마스킹 결과는 [테스트 로그로 확인](../README.kr.md#2-테스트-로그로-마스킹-확인)하세요.

## 1. 미리보기 서버 실행

이미 프록시가 실행 중이라면 종료하지 말고 2단계로 이동하세요. 전달 모드에서도 `/preview`는 외부로 보내지 않습니다.

새로 시작할 때는 저장소 루트에서 실행하세요. 기본 주소는 `http://127.0.0.1:4318`이며, 종료할 때는 `Ctrl+C`를 누르세요.

```sh
bin/otel-privacy-proxy serve
```

`--forward-to`를 생략하면 `/preview`만 받으며 표준 OTLP 경로는 `404`를 반환합니다.

[로컬 인증서](https.kr.md)를 발급했다면 HTTPS로 실행됩니다. 도메인이 여러 개면 실행 명령에 `--domain otel.example.test`처럼 도메인을 지정하세요.

## 2. 합성 데이터로 확인

다른 터미널에서 **실행 중인 프록시 주소**에 `/preview`를 붙여 요청하세요. 프로토콜과 포트는 실제 설정에 맞추세요.
HTTPS라면 `https://otel.example.test:4318/preview` 또는 `https://otel.example.test/preview`(443)처럼 인증서 도메인을 쓰고 `curl`에 `--cacert`로 발급 CA 파일을 지정하세요.

```sh
curl --noproxy '*' -sS http://127.0.0.1:4318/preview \
  -H 'Content-Type: application/json' --data-binary @- <<'JSON'
{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{
  "name":"claude_code.token.usage",
  "sum":{"dataPoints":[
    {"attributes":[{"key":"type","value":{"stringValue":"input"}}],"asInt":"12"},
    {"attributes":[{"key":"type","value":{"stringValue":"output"}}],"asDouble":3}
  ]}
}]}]}]}
JSON
```

기대 응답: `{"input":12,"output":3,"cacheRead":0,"cacheCreation":0}`

직접 실행한 서버의 콘솔에는 성공한 요청의 합계만 표시됩니다.

```text
[1] 필터 결과: {"input":12,"output":3,"cacheRead":0,"cacheCreation":0}
```

## 원문도 함께 보기

원문에는 민감정보가 그대로 표시되므로 **합성 데이터에만** 사용하세요. 아래 예시는 미리보기 전용입니다. 실행 중인 전달 서비스나 프록시를 이 명령으로 대체하면 OTLP 전송이 중단됩니다.

직접 실행한 미리보기 서버를 다시 시작할 때는 `--domain`, `--port` 등 기존 옵션을 유지하고 `--log-preview`만 추가하세요.

```sh
bin/otel-privacy-proxy serve --log-preview
```

예를 들어 빈 메트릭 목록을 전송하면 다음과 같이 표시됩니다.

```text
[1] 원문: {"resourceMetrics":[]}
[1] 필터 결과: {"input":0,"output":0,"cacheRead":0,"cacheCreation":0}
```

번호는 서버를 시작할 때마다 1부터 매깁니다. 원문은 성공한 요청의 UTF-8 본문으로, 공백과 줄바꿈도 유지합니다. 헤더와 거부된 요청의 본문은 출력하지 않습니다.

콘솔 출력은 터미널 기록이나 리디렉션한 파일에 남을 수 있습니다. 서버는 자체 로그 파일을 만들지 않으며 로컬 인증 기능이 없습니다.

## 집계 기준과 오류

- 현재 요청 안에서 `type`이 `input`, `output`, `cacheRead`, `cacheCreation`인 토큰만 합산합니다. 다른 메트릭과 알 수 없는 종류는 제외합니다. 누적값을 증분으로 바꾸거나 요청 간 합산하지 않습니다.
- `400`: JSON 형식이나 토큰 수가 잘못됐거나, 키가 중복됐거나, 안전한 정수 범위를 넘었습니다.
- `413`: 본문이 1 MiB를 초과했습니다.
- `415`: 압축하지 않은 `application/json` 요청만 지원합니다.
