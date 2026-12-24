# macOS에서 자동 실행하고 전송 확인하기

[English](macos.md) · **한국어**

[직접 실행](../README.kr.md#빠른-시작)으로 연결을 확인했다면 서비스를 등록해 터미널을 닫아도 프록시를 계속 실행할 수 있습니다.
이미 설치했다면 [상태와 로그](#운영-로그와-관리), [실시간 전송 확인](#실시간-전송-확인), [403 진단](#본문-없이-403-원인-좁히기)으로 이동하세요.

## 설치

`/usr/bin/log emit --public`을 지원하는 macOS에서 로그인 계정의 `HOME`을 사용하세요.
**일반 사용자로 실행하세요.** `sudo bin/otel-privacy-proxy install`은 사용하지 마세요. HTTPS가 필요하면 설치 전에 [인증서와 도메인](https.kr.md)을 준비하세요.

직접 실행한 프록시는 `Ctrl+C`로 종료하세요. 저장소 루트에서 아래 주소를 실제 수집기 기본 주소로 바꿔 실행하세요.

```sh
bin/otel-privacy-proxy install --port 4318 --forward-to http://127.0.0.1:14318
```

1. `Forward to`(수집기), `Local bind`(로컬 수신 주소), `Client endpoint`(Claude Code에 넣을 주소)를 확인하세요. HTTPS라면 IP가 아닌 인증서 도메인을 사용하세요.
2. `y`로 등록하거나 Enter로 취소하세요. 인자를 모두 지정해도 터미널에서는 최종 확인을 요청합니다. HTTPS 443 수신 권한이 없으면 [시스템 등록 절차](#https-443-소켓-활성화)를 따르세요.
3. `bin/otel-privacy-proxy status`에서 `state = running`을, `bin/otel-privacy-proxy logs`에서 **이번 실행의** `Proxy started port=4318`을 확인하세요. HTTPS라면 `Local mapping verified`도 확인하세요. 주소 경고가 있으면 실제 데이터를 보내기 전에 이름 해석부터 수정하세요.

일반 계정으로 포트를 열 수 있으면 `~/Library/LaunchAgents/local.otel-privacy-proxy.plist`를 만들어 바로 등록합니다.
이후 로그인 시 시작하고 비정상 종료 시 `launchd`가 재시작합니다. 등록 성공 자체는 포트 수신이나 수집기 연결 성공을 보장하지 않습니다.
설치기는 `/etc/hosts`, 신뢰 저장소, Claude Code 설정을 변경하지 않습니다.

### 포트 선택과 자동화

인자 없이 `bin/otel-privacy-proxy install`을 실행하면 수집기 주소와 로컬 수신 포트를 묻습니다. `--forward-to`와 `--port`로 지정한 값은 다시 묻지 않습니다.
**로컬 수신 포트는 Claude Code가 접속하는 포트**입니다. 수집기 포트와 달라도 됩니다.

- `https://otel.example.com`이면 `443`, `https://otel.example.com:4318`이면 `4318`을 제안합니다. Enter로 제안을 수락하거나 다른 지원 포트를 입력하세요. 수집기 포트가 `14318`처럼 지원 범위 밖이거나 그 포트로 전달하면 프록시 자신에게 되돌아가는 경우에는 직접 선택해야 합니다.
- `443`을 선택해도 인증서가 없으면 HTTP입니다. HTTPS가 필요하면 **설치 전에** 인증서를 준비하세요. 직접 실행할 때와 같은 방식으로 인증서를 선택하며, 이후 로그인·재시작에도 설치 당시 프로토콜과 인증서 경로를 유지합니다. 설치 시 `--log-preview`는 사용할 수 없습니다.
- 자동화에서는 입력을 터미널이 아닌 곳에서 받도록 하세요(예: `bin/otel-privacy-proxy install --port 4318 --forward-to http://127.0.0.1:14318 </dev/null`). 이때 `--forward-to`는 필수이고, `--port`를 생략하면 기본값 `4318`을 사용합니다.

### 포트를 열지 못할 때

설치기는 설정과 인증서를 검증하고 `127.0.0.1`의 선택한 포트를 잠시 열었다가 닫습니다. 시스템 소켓 활성화를 제안할 때는 `::1`도 검사합니다. 권한 부족으로 점유 여부가 가려질 수 있어 실제 두 소켓의 인계까지 확인합니다. 검사 중에는 수집기로 요청을 보내지 않고 다른 포트로 자동 전환하지 않습니다.

- `permission denied`: 현재 계정에 수신 권한이 없습니다. 대화형 HTTPS `443` 설치에서만 [시스템 등록](#https-443-소켓-활성화)을 제안합니다. 그 외에는 등록하지 않습니다.
- `port already in use`: 다른 프로세스가 이미 사용 중입니다. 해당 프로세스를 확인하거나 프록시와 Claude Code의 포트를 함께 변경하세요.

## 운영 로그와 관리

| 명령                               | 동작                                                                 |
| ---------------------------------- | -------------------------------------------------------------------- |
| `bin/otel-privacy-proxy logs`      | 최근 15분의 macOS 통합 로그 조회                                     |
| `bin/otel-privacy-proxy logs -f`   | 운영 로그 실시간 조회                                                |
| `bin/otel-privacy-proxy status`    | 현재 사용자 서비스 상태와 PID 확인                                   |
| `bin/otel-privacy-proxy restart`   | 서비스 재시작 (기존 디버그 구독 종료)                                |
| `bin/otel-privacy-proxy uninstall` | 서비스 중지 및 자동 실행 등록 해제. 인증서와 Claude Code 설정은 유지 |

운영 로그에는 시작 상태, 이름 해석 확인, 60초마다 신호별 HTTP 2xx 완료 건수(없으면 생략), 전달 실패를 기록합니다. 같은 신호·결과의 실패는 첫 건만 즉시 기록하고 매 집계 구간마다 제한을 초기화합니다. 로그 기록 프로세스는 최대 4개까지 동시에 실행하며, 한도에 도달하면 새 운영 로그를 생략합니다. 로그 오류가 나도 전달은 계속합니다. 보관 기간은 macOS가 관리합니다.

### 설정을 바꾸거나 이전 서비스에서 전환

서비스는 실행 파일과 인증서의 절대 경로를 저장합니다. 위치나 수집기 설정을 바꾸려면 기존 옵션을 확인한 뒤 `bin/otel-privacy-proxy uninstall`로 제거하고 다시 설치하세요. 기존 등록 파일은 덮어쓰지 않습니다. 같은 위치에 다시 빌드했다면 `bin/otel-privacy-proxy restart`만 실행하세요. `go run`은 임시 실행 파일의 경로를 등록하므로 설치에 사용하지 마세요.

이 프로그램이 등록하지 않은 서비스는 관리하지 않습니다. 이전 Node.js·Bun 버전으로 등록한 서비스는 그 버전의 `service.sh uninstall`로 먼저 제거하세요.

## 실시간 전송 확인

**마스킹된 본문에도 이메일·세션 ID가 남을 수 있습니다.** 본문이 필요 없다면 [헤더만 확인하세요](#본문-없이-403-원인-좁히기).

```sh
bin/otel-privacy-proxy debug
```

`Live debug connected`가 보이면 Claude Code에서 민감하지 않은 테스트 메시지를 보내세요. 연결 이후에 전송을 시작한 로그·메트릭·트레이스의 결과와 마스킹된 JSON이 **계속 표시**됩니다. `Ctrl+C`는 디버그만 종료하고 프록시는 계속 실행합니다.

```text
[DEBUG] POST /v1/logs → 200 (32ms)
{"resourceLogs":[]}
```

- **`--count`는 선택 사항입니다.** `--logs`, `--metrics`, `--traces` 중 하나로 신호를 선택하고, 자동 종료하려면 `--count N`을 추가하세요. 예: `bin/otel-privacy-proxy debug --logs --count 1`은 다음 로그 요청 한 건만 표시합니다. 한 요청에 여러 이벤트가 들어갈 수 있습니다.
- 같은 계정의 실행 중인 서비스에 Unix 소켓(`~/.otel-privacy-proxy-run/debug.sock`)으로 연결합니다. 디버그용 TCP 포트를 열거나 서버를 재시작하지 않습니다. `bin/otel-privacy-proxy serve`로 직접 실행한 프로세스에는 연결할 수 없습니다.
- 전송에 사용한 JSON 문자열을 그대로 보여줍니다. 응답이 없으면 `no response`, 2xx 응답 처리 중 실패하면 `interrupted`로 표시합니다. 이는 **전송 시도**이며, HTTP 2xx도 모든 레코드의 수집을 보장하지 않습니다. 과거 요청, 헤더, 마스킹 전 본문, 수집기 응답 본문, `/preview`는 표시하지 않습니다.
- 프록시는 본문 이력을 보관하거나 시스템 로그에 쓰지 않지만, 터미널 기록이나 리디렉션한 파일에는 남을 수 있습니다. 느린 구독자는 다음 결과가 도착하거나 쓰기 지연이 3초를 넘기면 연결이 종료될 수 있습니다.

## 본문 없이 403 원인 좁히기

```sh
bin/otel-privacy-proxy debug --headers --count 2
```

`connected` 이후 **전달 시도**마다 한 줄의 JSON만 표시합니다. `--logs`, `--metrics`, `--traces` 중 하나로 좁힐 수 있습니다. 기본 `debug`와 다른 전용 경로를 쓰며, 구버전 서비스에는 연결을 거부합니다.

- `inbound`(수신)와 `outbound`(전달 요청에 설정된 헤더)를 비교하세요. `authorization`, `apiKey`(`X-Api-Key`·`Api-Key`·`X-Functions-Key` 중 하나), `userAgent`, `via`, `contentEncoding`은 **존재 여부**입니다. `contentType`은 JSON 여부만 구분합니다. `true → false`는 헤더가 빠졌다는 뜻이지 403의 원인이라는 증거는 아닙니다.
- `signal`, `result`, `ms`는 신호·상위 HTTP 결과·경과 시간입니다. `peer`는 응답 소켓의 상대 IP이며 확인할 수 없으면 `null`입니다. `response.wwwAuthenticate`와 `response.forbiddenIp`는 각각 `WWW-Authenticate`, `X-Ms-Forbidden-Ip` 헤더가 있는지 나타냅니다. 응답이 없으면 `response`는 `null`입니다.
- 응답 사유 문구, 헤더 원문, 도메인, 본문은 표시하지 않습니다. 요약은 운영 로그에 남기지 않지만 터미널에는 IP가 남을 수 있습니다. 로컬에서 거절한 요청(예: 압축된 요청의 415)과 `/preview`는 대상이 아닙니다. 설치 전에도 거절됐는지는 수집기 기록으로 확인하세요.

## HTTPS 443 소켓 활성화

[해당 도메인의 인증서와 로컬 주소 매핑](https.kr.md#실제-수집기와-같은-도메인-사용)을 먼저 준비하세요.

```sh
bin/otel-privacy-proxy install --port 443 --domain otel.example.com --forward-to https://otel.example.com
```

1. 일반 사용자로 실행하고 `Forward to`, `Local bind`, `Client endpoint`를 확인하세요. HTTPS `443`을 직접 열 수 없으면 `LaunchDaemon` 설치 여부를 묻습니다. `y`를 누르면 시스템 등록 명령만 `sudo`로 실행합니다. Enter나 `n`은 취소입니다. 비대화형 설치에서는 `sudo`를 요청하지 않습니다.
2. `launchd`가 `127.0.0.1:443`과 `[::1]:443`만 열고, 설치한 계정의 권한으로 프록시를 실행합니다. 프록시는 두 TCP 소켓을 직접 넘겨받아 TLS와 마스킹을 처리합니다. 예상과 다른 주소·포트 또는 누락된 소켓은 거부합니다.
3. 설치기는 임시 설정으로 서비스를 시작합니다. `launchctl`의 서비스 PID와 비공개 디버그 소켓이 응답한 PID가 일치해야 **재부팅 시 자동 실행**을 등록합니다. 준비 확인 중 `Ctrl+C`로 취소하거나 시작에 실패하면 새 서비스를 내리려고 시도합니다. `cannot unload`가 표시되면 자동 실행 등록에 실패했어도 해당 서비스가 실행 중일 수 있습니다.
4. `bin/otel-privacy-proxy status`에서 `state = running`을, `bin/otel-privacy-proxy logs`에서 이번 실행의 `Proxy started port=443` 및 `Local mapping verified`를 확인하세요. 이 검사는 클라이언트의 CA 신뢰나 수집기 연결 성공을 보장하지 않습니다.

### IPv4와 IPv6 수신 확인

주소 매핑을 바꾸지 않고 `/preview`로 로컬 HTTPS 연결을 확인할 수 있습니다. 수집기로는 전송하지 않습니다.

- `host`와 `port`는 인증서 도메인과 실제 수신 포트로, `--cacert` 경로는 발급 시 출력된 `Root CA` 경로로 바꾸세요.
- 직접 실행한 프록시나 LaunchAgent는 IPv4만 수신하므로 `for` 줄에서 `'[::1]'`을 빼고 `127.0.0.1`만 검사하세요.

```sh
host=otel.example.com
port=443
for ip in 127.0.0.1 '[::1]'; do
  curl --noproxy '*' --cacert "$HOME/.config/otel-privacy-proxy/ca/${host}/root-ca.pem" \
    --resolve "${host}:${port}:${ip}" -fsS -w ' %{remote_ip} HTTP %{http_code}\n' \
    -H 'Content-Type: application/json' -d '{"resourceMetrics":[]}' "https://${host}:${port}/preview"
done
```

각 IP에서 HTTP 200을 확인하세요. 주소 매핑 검사는 OS가 조회한 모든 주소가 실제 수신하는 루프백 중 하나일 때만 통과합니다.

### 시스템 서비스 관리

같은 계정에서는 설치·재시작·삭제 중 하나만 진행할 수 있습니다. `/Library/LaunchDaemons/local.otel-privacy-proxy.https.<UID>.plist`는 시스템에 등록되므로 로그아웃 후에도 실행될 수 있고 재부팅 시에도 시작합니다. 해당 계정의 홈, 실행 파일, 인증서가 접근 가능해야 합니다. 로컬 443은 컴퓨터 전체에서 공유하는 포트입니다. `status`, `logs`, `debug`는 일반 사용자로 사용하고, `restart`, `uninstall`은 `sudo` 인증을 요청할 수 있습니다. 제거해도 인증서와 주소 매핑은 남습니다.
