# Claude Code 도구 호출 테스트 표본

[English](README.md) · **한국어**

저장소 루트에서 실행하세요. 별도 계정이나 수집기 없이 저장된 OTLP/HTTP JSON을 재생합니다.

```sh
go test ./internal/otlp -run TestToolCallSamples -v
```

| 표본                                                  | 검증하는 동작                                                                        |
| ----------------------------------------------------- | ------------------------------------------------------------------------------------ |
| `logs/tool-calls.json`, `traces/tool-calls.json`      | 도구 인자·출력·오류는 가리고 호출 ID와 스팬 연결은 유지합니다.                       |
| `logs/linked-call.json`                               | 트레이스 ID 없이도 결정과 결과를 같은 호출 ID로 연결하고 문자열 계측값을 보존합니다. |
| `logs/mixed-outcomes.json`                            | 성공과 실패를 구분하고 실패한 호출의 오류 원문은 가립니다.                           |
| `metrics/tool-calls.json`, `metrics/token-types.json` | 입력·출력·캐시 읽기·캐시 생성 토큰을 구분합니다.                                     |
| `metrics/multi-series.json`                           | 여러 시계열의 토큰을 종류별로 합산합니다.                                            |

표본은 테스트 입력입니다. 기대값은 [테스트 코드](../../internal/otlp/samples_test.go)에서 별도로 정의합니다.

[새 표본 수집 방법](../../docs/fixtures.kr.md)
