# Claude Code 도구 호출 표본 수집하기

[English](fixtures.md) · **한국어**

[기존 표본 재생](../testdata/otlp/README.kr.md)에는 실제 계정이 필요 없습니다. 새 표본을 수집하면 Claude Code 사용량이 발생합니다.

[수집 도구](../internal/capture)는 마스킹된 데이터에서 표본을 선별합니다. 기존 수집기로의 전송은 계속됩니다.

## 1. 프록시 연결 확인

저장소 루트에서 `bin/otel-privacy-proxy status`로 [macOS 서비스](macos.kr.md)가 실행 중인지 확인하세요.
수집기 도메인은 프록시가 수신하는 루프백 주소로만 해석되어야 합니다.

[실제 수신 포트에서 로컬 CA와 `/preview` 응답](macos.kr.md#ipv4와-ipv6-수신-확인)을 검증하세요.
IPv4 전용이면 `127.0.0.1`만, 이중 스택이면 `::1`도 확인하세요.

## 2. 첫 번째 터미널에서 수집 시작

```sh
bin/otel-privacy-proxy capture
```

`Ready: <새 UUID> <임시 디렉터리>`가 나오면 이 터미널을 열어 두세요. 아직 모델을 호출하지 않은 상태입니다.
수집 도구는 임시 디렉터리에 `probe/sample.txt`를 만들고 새 UUID에 해당하는 이벤트만 선별합니다.

## 3. 두 번째 터미널에서 테스트 실행

`<임시 디렉터리>`와 `<새 UUID>`를 첫 번째 터미널에 표시된 값으로 바꾸세요.
`NODE_EXTRA_CA_CERTS`는 [인증서 발급](https.kr.md#로컬-인증서-발급) 시 표시된 `Root CA` 경로로 맞추세요.

```sh
(
  cd '<임시 디렉터리>/probe' || exit 1
  NODE_EXTRA_CA_CERTS="$HOME/.config/otel-privacy-proxy/ca/<도메인>/root-ca.pem" \
    claude -p --session-id '<새 UUID>' --no-session-persistence --restricted --safe-mode \
    --strict-mcp-config --tools Read --max-turns 3 -- \
    '현재 폴더의 sample.txt만 Read로 한 번 읽고 줄 수만 답하세요. 다른 파일은 읽지 마세요.'
)
```

### 성공과 실패를 함께 수집하려면

위 명령을 다음과 같이 바꿔 대화형으로 실행하세요. 대화형 세션은 로컬 기록에 남을 수 있습니다.

1. 위 명령에서 `-p`, `--no-session-persistence`, `--max-turns 3`을 빼세요.
2. 이 명령에만 `OTEL_LOGS_EXPORT_INTERVAL=5000 OTEL_METRIC_EXPORT_INTERVAL=10000`을 `NODE_EXTRA_CA_CERTS` 앞에 추가하세요.
3. 프롬프트를 `현재 폴더의 sample.txt와 missing.txt만 Read로 각각 한 번 읽고 첫 파일의 줄 수와 두 번째 파일의 존재 여부만 답하세요.`로 바꾸세요.
4. 응답 후 60초 기다렸다가 `/exit`로 종료하세요.

## 4. 저장 결과 확인

첫 번째 터미널에 `Saved: logs …` 등이 나오면 마지막 전송을 기다린 뒤 `Ctrl+C`로 구독을 종료하세요.
10분이 지나거나 모든 세션을 합쳐 디버그 전송이 100건에 도달하면 자동 종료됩니다.

- 임시 디렉터리(`0700`)에 `001-logs.json`처럼 번호가 붙은 파일(`0600`)이 생성됩니다. 출처(`masked-debug`), 신호, 전달 응답 상태와 선별한 `payload`만 기록합니다. 전송에 실패해도 파일은 생성될 수 있습니다.
- 세션 ID가 없거나 다른 항목은 제외합니다. 도구 결정·결과 로그, 도구 스팬과 출력 이벤트, 토큰 포인트만 남깁니다. 추적이 꺼져 있으면 출력 이벤트가 없을 수 있습니다.
- 절대 시각을 이동하고 연결 ID를 다시 부여합니다. `capture.series`는 실제 모델명이나 속성을 저장하지 않고 토큰 계열을 구분하기 위한 수집별 가상 값입니다.

**저장된 파일은 마스킹 후 관측값입니다.** 마스킹 전 원본이나 테스트 정답으로 쓰지 마세요.
임시 디렉터리와 `Ready` 출력은 공유하지 마세요. 저장소에는 수집 환경이나 전송 기록을 제외하고, 가상 값으로 바꾼 입력과 별도로 작성한 기대값만 추가하세요.
