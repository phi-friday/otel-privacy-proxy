#!/usr/bin/env bash
set -euo pipefail
umask 077
export LC_ALL=C

domain=${1-}
label='[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?'
dns_name="^$label(\\.$label)*$"
if [[ $# != 1 || ${#domain} -gt 253 || ! $domain =~ $dns_name || $domain =~ ^[0-9.]+$ ]]; then
  echo "Usage: $0 <domain> (e.g. otel.example.test)" >&2
  exit 2
fi

if [[ $(openssl req -help 2>&1) != *-CAkey* ]]; then
  echo 'OpenSSL 3 or newer is required (openssl req -CAkey).' >&2
  exit 1
fi

domain=$(printf '%s' "$domain" | tr '[:upper:]' '[:lower:]')
config_home=${XDG_CONFIG_HOME:-}
if [[ $config_home != /* ]]; then
  config_home="${HOME:?}/.config"
fi
base="$config_home/otel-privacy-proxy"
ca_dir="$base/ca/$domain"
ca="$ca_dir/root-ca.pem"
ca_key="$ca_dir/root-ca-key.pem"
dir="$base/certs/$domain"
req=(-x509 -config /dev/null -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -noenc -sha256)

if [[ -e "$dir" ]]; then
  echo "Refusing to overwrite existing credentials: $dir" >&2
  exit 1
fi

# Publish each pair with one rename. mv -n can return success after skipping a race.
publish() {
  mv -n "$1" "$2/"
  if [[ -d "$1" ]]; then
    echo "Refusing to overwrite existing credentials: $2/${1##*/}" >&2
    exit 1
  fi
}

mkdir -p "$base"
work=$(mktemp -d "$base/.issue.XXXXXXXX")
shopt -s nullglob
trap 'rm -f "$work"/*/*/*.pem; rmdir "$work"/*/* "$work"/* "$work"' EXIT
mkdir "$work/ca" "$work/certs"

# Browsers may trust this CA, so its key must be useless for other names. It covers the domain
# and its subdomains. Names of other types are not limited by that, so IP addresses are excluded.
if [[ ! -e "$ca_dir" ]]; then
  mkdir "$work/ca/$domain"
  openssl req "${req[@]}" -days 3650 -subj '/CN=OTel Privacy Proxy Local Root CA' \
    -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' \
    -addext 'keyUsage=critical,keyCertSign,cRLSign' \
    -addext 'extendedKeyUsage=serverAuth' \
    -addext "nameConstraints=critical,permitted;DNS:$domain,excluded;IP:0.0.0.0/0.0.0.0,excluded;IP:::/::" \
    -addext 'subjectKeyIdentifier=hash' \
    -keyout "$work/ca/$domain/root-ca-key.pem" -out "$work/ca/$domain/root-ca.pem"
  mkdir -p "$base/ca"
  publish "$work/ca/$domain" "$base/ca"
fi

# umask only applies to new keys. find -type f also excludes symlinks.
if [[ ! -O "$ca_key" || -z $(find "$ca_key" -prune -type f \( -perm 600 -o -perm 400 \) -print) ]]; then
  echo "Expected a CA key owned by you with mode 600 or 400: $ca_key" >&2
  exit 1
fi

# The DNS SAN holds the full hostname; X.509 limits a common name to 64 characters.
subject='/O=OTel Privacy Proxy'
if (( ${#domain} <= 64 )); then
  subject="/CN=$domain"
fi

stage="$work/certs/$domain"
mkdir "$stage"
openssl req "${req[@]}" -days 365 -subj "$subject" -CA "$ca" -CAkey "$ca_key" \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'keyUsage=critical,digitalSignature' \
  -addext 'extendedKeyUsage=serverAuth' \
  -addext "subjectAltName=DNS:$domain" \
  -keyout "$stage/privkey.pem" -out "$stage/fullchain.pem"

openssl verify -CAfile "$ca" -purpose sslserver -verify_hostname "$domain" "$stage/fullchain.pem" >/dev/null
mkdir -p "$base/certs"
publish "$stage" "$base/certs"
printf 'Root CA: %s\n' "$ca"
printf 'Trust it in macOS browsers: make trust DOMAIN=%s\n' "$domain"
if [[ ${XDG_CONFIG_HOME:-} == /* ]]; then
  printf 'Use the same XDG_CONFIG_HOME when starting the server: %s\n' "$config_home"
fi
printf 'Start: bin/otel-privacy-proxy serve --domain %s\n' "$domain"
printf 'With only one domain: bin/otel-privacy-proxy serve\n'
printf 'Optional manual paths:\n--cert %s\n--key %s\n' "$dir/fullchain.pem" "$dir/privkey.pem"
