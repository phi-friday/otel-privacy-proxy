# 로컬 HTTPS 설정

[English](https.md) · **한국어**

Claude Code와 프록시 사이를 HTTPS로 연결하는 방법입니다. 프록시에서 수집기로 나가는 연결은 `--forward-to`에 지정한 주소를 따릅니다.

- 로컬 전용 도메인을 쓸 수 있으면 아래 예시의 `otel.example.test`를 사용하세요.
- Claude Code에 설정된 주소를 바꿀 수 없다면 [실제 수집기와 같은 도메인 사용](#실제-수집기와-같은-도메인-사용)을 먼저 읽으세요.

## 로컬 인증서 발급

저장소 루트에서 OpenSSL 3 이상으로 도메인마다 한 번만 실행하세요.

```sh
./generate-certs.sh otel.example.test
```

- 이 컴퓨터에서 `otel.example.test`가 `127.0.0.1`로만 해석되게 하세요. macOS에서는 필요하면 `/etc/hosts`에 `127.0.0.1 otel.example.test`를 추가하세요.
- 스크립트가 출력한 **`Root CA` 경로**를 확인하세요. Claude Code만 쓴다면 macOS 키체인에 설치할 필요는 없습니다. 브라우저도 쓴다면 [브라우저에서 CA 신뢰](#브라우저에서-ca-신뢰)를 따르세요. 개인키(`root-ca-key.pem`, `privkey.pem`)는 공유하지 마세요.

## 프록시 실행

기존 프록시를 종료하고 아래 수집기 주소를 실제 주소로 바꿔 실행하세요. 발급한 도메인이 하나면 `--domain`을 생략할 수 있습니다.

```sh
bin/otel-privacy-proxy serve --domain otel.example.test --forward-to http://127.0.0.1:14318
```

시작 로그에 `[OK] otel.example.test → 127.0.0.1`이 나오는지 확인하세요. **`[WARN]`이 나오면** 실제 데이터를 보내기 전에 이름 해석을 수정하고 다시 시작하세요.

[미리보기](preview.kr.md)만 쓸 때는 `--forward-to`와 수집기 주소를 빼고 `https://otel.example.test:4318/preview`로 요청하세요.

## Claude Code에 CA 적용

[Claude Code 설정](../README.kr.md#3-claude-code-연결)의 `OTEL_EXPORTER_OTLP_ENDPOINT`에는 **인증서 도메인과 프록시 수신 포트**를 넣으세요. 예: `https://otel.example.test:4318`. 포트를 생략하면 `443`입니다.

기존 주소는 도메인과 수신 포트가 모두 맞고 경로가 없을 때만 그대로 사용하세요. 수집기에 `/otlp` 같은 경로가 필요하면 `--forward-to`에만 붙이세요.

다른 터미널에서 `ca`를 인증서 발급 시 출력된 `Root CA` 경로로 설정하고 Claude Code를 실행하세요.

```sh
ca="$HOME/.config/otel-privacy-proxy/ca/otel.example.test/root-ca.pem"
NODE_EXTRA_CA_CERTS="$ca" claude
```

**해제:** 종료한 뒤 `claude`만 실행하세요. 위 명령은 시스템이나 셸의 신뢰 설정을 바꾸지 않습니다. 이 CA는 OTLP뿐 아니라 해당 Claude Code의 다른 HTTPS 연결과 환경 변수를 상속한 자식 프로세스에도 적용될 수 있습니다.

### 첫 전송 확인

`--forward-to`로 프록시를 실행하고, 로그·메트릭 모두 프록시의 HTTPS 주소로 `http/json`을 보내도록 설정하세요.
위에서 `ca`를 설정한 셸에서 다음 명령으로 Claude Code를 실행하세요.

```sh
log=$(mktemp "${TMPDIR:-/tmp}/claude-ca.XXXXXX")
OTEL_LOGS_EXPORT_INTERVAL=1000 OTEL_METRIC_EXPORT_INTERVAL=1000 \
  NODE_EXTRA_CA_CERTS="$ca" claude --debug-file "$log"
```

민감하지 않은 테스트 메시지 한 건을 보내고 5초 뒤 `/exit`로 종료하세요. 같은 셸에서 아래 명령으로 결과만 확인하세요. 디버그 파일에는 민감정보가 있을 수 있으므로 공유하지 마세요.

```sh
grep -Eo 'CA certs: Appended extra certificates from NODE_EXTRA_CA_CERTS|First (logs|metrics) export: (SUCCESS|FAILED)' "$log"
```

- `CA certs: Appended extra certificates …`는 Claude Code가 CA 파일을 읽었다는 의미입니다. `/status`에 경로만 보이는 것과 다릅니다.
- `First logs export: SUCCESS`와 `First metrics export: SUCCESS`는 각각 설정된 대상에 첫 전송이 성공했다는 의미입니다. 프록시를 거쳤는지는 신호별 주소와 수집기에서 받은 마스킹 결과를 확인하세요.
- `FAILED`는 전송 실패입니다. 아무 결과가 없으면 성공 여부를 판단할 수 없습니다. 로그 문구는 Claude Code 2.1.351 기준입니다.

공식 문서: [추가 CA 설정](https://code.claude.com/docs/en/network-config#custom-ca-certificates) · [OTLP 전송 설정](https://code.claude.com/docs/en/monitoring-usage)

## 실제 수집기와 같은 도메인 사용

아래 예시의 `otel.example.com`을 실제 수집기 전용 도메인으로 바꾸세요. 기존 주소에 `/otlp` 같은 접두 경로가 고정되어 있으면 이 방법으로 같은 주소를 유지할 수 없습니다. `HTTP_PROXY`나 `HTTPS_PROXY`는 필요 없습니다.

1. [로컬 인증서 발급](#로컬-인증서-발급) 단계에서 `./generate-certs.sh otel.example.com`처럼 **실제 도메인 이름**을 사용하세요. 실제 수집기의 개인키는 필요하지 않습니다.
2. `/etc/hosts`에 `127.0.0.1 otel.example.com`을 추가하세요. 이 설정은 포트와 관계없이 이 컴퓨터의 OS 이름 해석을 사용하는 다른 프로그램에도 영향을 줍니다. 같은 도메인의 웹 화면과 API는 [프록시가 중계](#같은-도메인의-웹-화면과-api)합니다.
3. Claude Code의 주소가 `https://otel.example.com`이면 로컬 `443` 포트에서 실행하세요. 수신 권한이 없다면 macOS에서 [HTTPS 443 소켓 활성화](macos.kr.md#https-443-소켓-활성화)를 사용하거나 Claude Code의 주소와 프록시 수신 포트를 **둘 다** `4318`로 변경하세요.

```sh
bin/otel-privacy-proxy serve --domain otel.example.com --port 443 --forward-to https://otel.example.com
```

시작 로그에 `[OK] otel.example.com → 127.0.0.1`이 표시되는지 확인한 뒤 [CA를 적용해 Claude Code를 다시 시작하세요](#claude-code에-ca-적용). `[WARN]`은 다른 주소가 섞여 있거나 이름을 확인할 수 없다는 뜻입니다. 프록시는 계속 실행되지만, 설정을 수정하고 프록시를 다시 시작해 확인하기 전에는 원본 데이터를 보내지 마세요.

- **수신 포트**는 Claude Code의 주소에 맞춥니다. `https://otel.example.com:4318`이면 `--port 4318`을 사용하세요.
- **전달 포트**는 별도입니다. 실제 수집기가 `4318`에서 HTTPS를 받으면 `--forward-to https://otel.example.com:4318`로 지정하세요.

### 같은 도메인의 웹 화면과 API

`/etc/hosts`는 경로를 구분하지 못하므로 수집기 도메인의 웹 화면과 API 요청도 프록시로 들어옵니다. HTTPS 프록시의 도메인이 `--forward-to`의 호스트명과 같고 `--forward-to`도 `https://`이면, 프록시는 텔레메트리 외 요청을 **실제 서버로 그대로 중계**합니다.

- 메서드, 경로, 쿼리, 본문과 **쿠키·인증 헤더**, 응답을 바꾸지 않습니다. `Via` 헤더만 추가합니다. WebSocket도 지원합니다. 중계 내용은 콘솔, 운영 로그, `debug`에 남기지 않습니다.
- 경로는 `--forward-to`의 접두 경로를 붙이지 않고 그대로 사용합니다. 포트는 `--forward-to`의 포트를 사용합니다.
- **`/v1`과 그 하위 경로, `/preview`는 중계하지 않습니다.** 마스킹 대상인 `POST /v1/{logs,metrics,traces}`와 로컬 미리보기를 제외하면 `404`입니다. 실제 서버가 이 경로를 다른 용도로 쓰면 접근할 수 없습니다.
- 원본 텔레메트리가 새지 않도록 `//v1/logs` 같은 변형, `%`가 포함된 이름(`%25`), OTLP gRPC 경로도 `404`로 막습니다. `GET`·`HEAD`가 아닌 요청은 `/otlp/v1/logs`처럼 접두 경로가 붙은 신호 경로, OTLP 내보내기 도구의 `User-Agent`, Protobuf 본문도 막습니다. 그 외 경로로 보낸 데이터는 **마스킹되지 않으므로** Claude Code의 주소에는 경로를 넣지 마세요.

### 브라우저에서 CA 신뢰

macOS의 Safari와 Chrome 계열 브라우저에서 위 화면을 열려면 저장소 루트에서 한 번 실행하고 macOS 인증 창에서 승인하세요. 그다음 브라우저를 완전히 종료하고 다시 여세요.

```sh
make trust
```

- 발급한 도메인이 여러 개면 `make trust DOMAIN=otel.example.com`처럼 지정하세요. 해제는 `make untrust`입니다.
- 현재 사용자의 로그인 키체인에 TLS 용도로만 등록하며 `sudo`를 사용하지 않습니다. 이 CA는 해당 도메인과 하위 도메인의 인증서만 서명할 수 있습니다. 제한이 없는 CA는 등록을 거부합니다.
- Firefox에서 경고가 계속 나오면 인증서 설정에서 `Root CA` 파일을 직접 가져오세요. 키체인을 사용하지 않는 도구에는 CA 파일을 따로 지정해야 합니다.

### 주소 확인과 보호 한계

프록시는 시작할 때 한 번만 OS의 이름 해석 결과를 확인합니다. `[OK]`는 그 시점의 로컬 주소 확인 결과이지 실제 수집기 연결 성공을 뜻하지 않습니다. 실행 중 `/etc/hosts` 변경을 감시하거나 직접 전송을 차단하지 않습니다. 설정이 바뀌면 원본이 프록시를 거치지 않고 수집기로 전송될 수 있습니다.

자동 선택하거나 `--domain`으로 지정한 도메인이 `--forward-to`의 호스트명과 같으면 프록시는 **수집기로 나갈 때만** `/etc/hosts` 대신 DNS에서 A·AAAA 레코드를 직접 조회합니다. 루프백과 미지정 주소는 제외하고, HTTPS의 `Host`, SNI, 인증서 검증에는 원래 도메인을 유지합니다. DNS에서 쓸 수 있는 주소를 얻지 못하거나 TLS 검증에 실패하면 OS 주소로 재시도하지 않고 `502`를 반환합니다.

## 인증서 선택과 저장 위치

- 발급한 도메인이 없고 TLS 인자도 없으면 HTTP로 실행합니다.
- 도메인이 여러 개면 자동으로 고르지 않습니다. `bin/otel-privacy-proxy serve --domain otel.example.test`처럼 도메인만 지정하세요. 전달하려면 `--forward-to`를 추가하세요.
- 별도 인증서는 `--domain otel.example.test --cert /path/fullchain.pem --key /path/privkey.pem`처럼 세 인자를 함께 주면 자동 선택보다 우선합니다. `--cert`에는 서버 인증서부터 시작하는 PEM 체인, `--key`에는 암호화되지 않은 PEM 개인키를 지정하세요. RSA-PSS 전용 개인키는 지원하지 않습니다. 해당 키를 사용했다면 발급 스크립트가 사용하는 P-256 등 지원되는 키로 인증서를 다시 발급하세요.
- 선택한 인증서나 키가 없거나 서로 맞지 않으면 HTTP로 전환하지 않고 시작을 거부합니다. 도메인은 인증서의 DNS SAN에 해당해야 합니다. 다른 `Host`는 `421`로 거부합니다.

**저장 위치:** 기본 경로는 `~/.config/otel-privacy-proxy/`입니다. 발급 스크립트는 `ca/<도메인>/`에 루트 CA를, `certs/<도메인>/`에 서버 인증서와 키를 저장합니다. 서버는 `certs/`만 읽습니다. 다른 위치를 쓰려면 인증서 발급과 프록시 실행 시 같은 절대 경로로 `XDG_CONFIG_HOME`을 설정하세요. 이때 기준 경로는 `$XDG_CONFIG_HOME/otel-privacy-proxy/`입니다.

도메인마다 그 도메인만 서명할 수 있는 사설 루트 CA(3,650일)를 만들고 서버 인증서(365일)를 서명합니다. 기존 파일을 덮어쓰거나 시스템 신뢰 설정을 바꾸지 않습니다. **이전 버전의 `~/.otel-privacy-proxy/`는 자동으로 옮기거나 검색하지 않습니다.** 기존 인증서를 그대로 쓰려면 위의 별도 인증서 방식으로 지정하세요.

직접 실행과 LaunchAgent는 `127.0.0.1`에서만 수신합니다. 새로 등록한 HTTPS 443 LaunchDaemon은 `127.0.0.1`과 `::1`에서 함께 수신합니다. `--port`는 `4318`(기본값) 또는 `443`을 지정합니다.

### 인증서 재발급

서버 인증서가 만료되기 전에 `certs/<도메인>/`을 `certs/.<도메인>.old`처럼 **점으로 시작하는 이름**으로 옮기고 다시 발급한 뒤 프록시를 재시작하세요. `ca/<도메인>/`이 있으면 같은 CA를 사용하므로 신뢰 설정은 그대로 유지됩니다.

이전 버전은 모든 도메인이 제한 없는 CA `ca/root-ca.pem`을 공유했습니다. 같은 방법으로 재발급하면 도메인별 CA가 새로 생깁니다. `NODE_EXTRA_CA_CERTS`의 경로를 `ca/<도메인>/root-ca.pem`으로 바꾸고 Claude Code를 다시 시작하세요. 모든 도메인을 재발급한 뒤에는 이전 `ca/root-ca.pem`과 `ca/root-ca-key.pem`을 삭제하세요.
