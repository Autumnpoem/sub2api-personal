#!/usr/bin/env bash
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
umask 022
die() { echo "$*" >&2; exit 1; }
usage() {
  cat <<'HELP'
First installation
  sudo ./install.sh --origins https://example.org --credential /absolute/path \
    [--upstream-port 8080] [--port 15937] [--tunnel-user USER --caddy /absolute/path [--tunnel-xff]]
  ./install.sh --user --origins http://127.0.0.1:15937 --credential /absolute/path
Upgrade from a new release with ./install.sh or remove with ./uninstall.sh.
Use the same scope (sudo or --user) each time. State is retained.
Only use --tunnel-xff if every tunnel overwrites X-Forwarded-For or appends the
verified peer at the right end. Use --no-tunnel-xff to disable it.
HELP
}
cd -- "$(dirname -- "$0")"
app=sub2-personal.service
edge=sub2-personal-edge.service
marker='# Managed by sub2-personal v1'
user=0 remove=0
xff= prior_xff=0
while (($#)); do
  case $1 in
    --help|-h) usage; exit 0 ;;
    --user) user=1 ;;
    --tunnel-xff) xff=1 ;;
    --no-tunnel-xff) xff=0 ;;
    --uninstall) remove=1 ;;
    --origins|--credential|--upstream-port|--port|--tunnel-user|--caddy)
      [[ $# -ge 2 && -n $2 ]] || die "Missing value for $1"
      case $1 in
        --origins) origins=$2 ;;
        --credential) credential=$2 ;;
        --upstream-port) upstream=$2 ;;
        --port) port=$2 ;;
        --tunnel-user) tunnel=$2 ;;
        --caddy) caddy=$2 ;;
      esac
      shift ;;
    *) die "Unknown argument $1" ;;
  esac
  shift
done
ctl=(systemctl)
if ((user)); then
  ctl+=(--user)
  dst=${XDG_DATA_HOME:-$HOME/.local/share}/sub2-personal
  state=${XDG_STATE_HOME:-$HOME/.local/state}/sub2-personal
  units=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
else
  ((EUID == 0)) || die 'Use sudo for a system installation, or specify --user.'
  dst=/opt/sub2-personal
  state=/var/lib/sub2-personal
  units=/etc/systemd/system
fi
for p in "$dst" "$units" "$state"; do
  [[ $p =~ ^/[a-zA-Z0-9_./@+-]+$ ]] || die "Unsupported directory path $p"
done
mkdir -p "$units" "$(dirname "$dst")"
exec 9<"$units"
flock -n 9 || die 'Another install or uninstall is running.'
[[ ! -L $dst && ! -L $units/$app && ! -L $units/$edge ]] || die 'Unexpected installation symlink.'
managed=0
if [[ -f $dst/install.conf ]]; then
  mapfile -t cfg < "$dst/install.conf"
  [[ ( ${#cfg[@]} == 7 || ${#cfg[@]} == 8 ) && ${cfg[0]} == "$marker" ]] || die 'Unknown configuration format.'
  prior_xff=${cfg[7]:-0}
  [[ $prior_xff == 0 || $prior_xff == 1 ]] || die 'Unknown client IP mode.'
  grep -Fxq "$marker" "$units/$app" || die 'Unrecognized service.'
  if [[ -n ${cfg[5]} ]]; then
    grep -Fxq "$marker" "$units/$edge" || die 'Unrecognized tunnel service.'
  fi
  managed=1
elif [[ -e $dst || -e $units/$app || -e $units/$edge ]]; then
  die 'Unknown installation at the destination. No changes made.'
fi

if ((remove)); then
  if ((!managed)); then echo 'Already uninstalled.'; exit 0; fi
  if [[ -n ${cfg[5]} ]]; then
    "${ctl[@]}" disable --now "$edge"
    if nft list table ip sub2_personal >/dev/null 2>&1; then nft delete table ip sub2_personal; fi
    rm -f -- "$units/$edge" "$dst/Caddyfile" "$dst/personal.nft"
  fi
  "${ctl[@]}" disable --now "$app"
  rm -f -- "$units/$app" "$dst/s2portal" "$dst/install.conf" "$dst/install.sh" "$dst/uninstall.sh"
  "${ctl[@]}" daemon-reload
  rmdir --ignore-fail-on-non-empty -- "$dst"
  echo "Uninstalled. Member state retained in $state. Sub2API data unchanged."
  exit 0
fi

if ((managed)); then
  : "${origins:=${cfg[1]}}" "${credential:=${cfg[2]}}" "${upstream:=${cfg[3]}}"
  : "${port:=${cfg[4]}}" "${tunnel:=${cfg[5]}}" "${caddy:=${cfg[6]}}"
  [[ $upstream == "${cfg[3]}" && $port == "${cfg[4]}" && $tunnel == "${cfg[5]}" && $caddy == "${cfg[6]}" ]] ||
    die 'To change routing, uninstall and reinstall. Member state is retained.'
else
  : "${upstream:=8080}" "${port:=15937}" "${tunnel:=}" "${caddy:=}"
fi
xff=${xff:-$prior_xff}
if ((xff)) && [[ -z $tunnel ]]; then die '--tunnel-xff requires a dedicated tunnel user and Caddy.'; fi
[[ -n ${origins:-} && -n ${credential:-} ]] || { usage; exit 2; }
[[ $credential =~ ^/[a-zA-Z0-9_./@+-]+$ && -f $credential && -r $credential ]] || die 'Invalid credential file path.'
grep -Eq '^ADMIN_API_KEY=[^[:space:]]+' "$credential" || die 'Expected ADMIN_API_KEY=... in credential file.'
for n in "$upstream" "$port"; do
  [[ $n =~ ^[1-9][0-9]{0,4}$ && $n -le 65535 ]] || die "Invalid port $n"
done
[[ $upstream != "$port" && $origins != *, ]] || die 'Check ports and origins.'
IFS=, read -r -a sites <<< "$origins"
[[ $origins != *$'\n'* ]] || die 'Invalid origins.'
for o in "${sites[@]}"; do
  [[ $o =~ ^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$ || $origins == "http://127.0.0.1:$port" ]] || die 'Expected comma-separated HTTPS origins with no path.'
done
[[ -f SHA256SUMS && -f s2portal ]] || die 'Use the Linux release archive or run python3 release.py and extract the resulting archive first.'
sha256sum --check --strict --quiet SHA256SUMS
listen=127.0.0.1:$port
files=(s2portal install.sh uninstall.sh install.conf)
services=("$app")
if [[ -n $tunnel || -n $caddy ]]; then
  [[ $user == 0 && $tunnel =~ ^[a-zA-Z_][a-zA-Z0-9_.-]*$ && $caddy =~ ^/[a-zA-Z0-9_./@+-]+$ && -x $caddy ]] ||
    die 'Tunnel mode requires sudo, --tunnel-user and --caddy.'
  [[ $(id -u "$tunnel") -gt 0 && -x /usr/sbin/nft ]] || die 'A dedicated non-root tunnel user and nft are required.'
  if ((!managed)) && nft list table ip sub2_personal >/dev/null 2>&1; then
    die 'The sub2_personal nft table is already in use.'
  fi
  listen=unix:/run/sub2-personal/portal.sock
  files+=(Caddyfile personal.nft)
  services+=("$edge")
fi
if ((!managed)); then
  [[ -z $(ss -ltnH "sport = :$port") ]] || die "Port $port is in use."
  for unit in "${services[@]}"; do
    [[ -z $("${ctl[@]}" show -p FragmentPath --value "$unit" 2>/dev/null) ]] || die "$unit already exists."
  done
fi
up=http://127.0.0.1:$upstream
gateway=http://127.0.0.1:$port
http=(curl -q --noproxy '*' -sS --max-time 6)
status=(-o /dev/null -w '%{http_code}')
"${http[@]}" -f -o /dev/null "$up/health"
declare -A baseline
for site in "${sites[@]}"; do
  h=${site#*://}
  baseline[$h]=$("${http[@]}" -H "Host: $h" "${status[@]}" "$up/v1/models")
done

tmp=$(mktemp -d "$(dirname "$dst")/.sub2-personal.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
cp s2portal install.sh uninstall.sh "$tmp/"
printf '%s\n' "$marker" "$origins" "$credential" "$upstream" "$port" "$tunnel" "$caddy" > "$tmp/install.conf"
if ((xff)); then printf '1\n' >> "$tmp/install.conf"; fi
if ((user)); then
  mkdir -p -m 0700 "$state"
  cat > "$tmp/$app" <<EOF
$marker
[Unit]
Description=Sub2API personal account gateway
After=network.target

[Service]
ExecStart=$dst/s2portal -gateway -upstream $up/api/v1 -listen $listen -state $state/members.json -credential $credential -origins $origins
NoNewPrivileges=yes
UMask=0077
Restart=on-failure
RestartSec=2
LimitCORE=0

[Install]
WantedBy=default.target
EOF
else
  sed -e "s|__CREDENTIAL__|$credential|g;s|__LISTEN__|$listen|g;s|__ORIGINS__|$origins|g;s|__UPSTREAM_PORT__|$upstream|g" "$app" > "$tmp/$app"
fi
if [[ -n $tunnel ]]; then
  sed "s|__CADDY__|$caddy|g" "$edge" > "$tmp/$edge"
  ip_mode='/#xff# /d'
  if ((xff)); then ip_mode='s/#xff# //'; fi
  for f in Caddyfile personal.nft; do
    sed -e "$ip_mode" -e "s|__EDGE_PORT__|$port|g;s|__UPSTREAM_PORT__|$upstream|g;s|__TUNNEL_USER__|$tunnel|g" "$f" > "$tmp/$f"
  done
  "$caddy" validate --config "$tmp/Caddyfile" --adapter caddyfile
  nft -c -f "$tmp/personal.nft"
fi

# Stage each replacement on its destination filesystem. The live binary can stay open.
atomic_copy() {
  local out
  out=$(mktemp "$2.new.XXXXXXXX")
  install -m "$3" "$1" "$out" && mv -Tf -- "$out" "$2" || { rm -f -- "$out"; return 1; }
}
reload_edge() {
  "${ctl[@]}" kill --kill-who=main --signal=USR1 "$edge"
}
replace_table() {
  # Replace only our own table in a single transaction, preserving connection tracking.
  { echo 'delete table ip sub2_personal'; cat "$1"; } | nft -f -
}
declare -A running enabled
for unit in "${services[@]}"; do
  running[$unit]=0 enabled[$unit]=0
  if "${ctl[@]}" is-active --quiet "$unit"; then running[$unit]=1; fi
  if "${ctl[@]}" is-enabled --quiet "$unit" 2>/dev/null; then enabled[$unit]=1; fi
done
mkdir "$tmp/old"
paths=()
for f in "${files[@]}"; do paths+=("$dst/$f"); done
for unit in "${services[@]}"; do paths+=("$units/$unit"); done
for p in "${paths[@]}"; do
  if [[ -f $p ]]; then cp -pL -- "$p" "$tmp/old/"; fi
done
reload=0 rules_changed=0
rollback() {
  trap - EXIT INT TERM
  set +e
  echo 'Installation failed. Restoring the previous deployment.' >&2
  local unit p old err=0
  for unit in "${services[@]}"; do
    if ((!running[$unit])); then "${ctl[@]}" stop "$unit" 2>/dev/null; fi
    if ((!enabled[$unit])); then "${ctl[@]}" disable "$unit" 2>/dev/null; fi
  done
  for p in "${paths[@]}"; do
    old=$tmp/old/${p##*/}
    if [[ -f $old ]]; then
      atomic_copy "$old" "$p" "$(stat -c %a "$old")" || err=1
    else
      rm -f -- "$p" || err=1
    fi
  done
  "${ctl[@]}" daemon-reload || err=1
  if ((running[$app])); then "${ctl[@]}" restart "$app" || err=1; fi
  if ((reload)); then reload_edge || err=1; fi
  if ((rules_changed)); then replace_table "$tmp/old/personal.nft" || err=1; fi
  if ((!managed)); then rmdir --ignore-fail-on-non-empty -- "$dst"; fi
  if ((err)); then echo "Check the services. Backup retained in $tmp/old." >&2
  else rm -rf -- "$tmp"; fi
  exit 1
}
mkdir -p "$dst"
trap rollback EXIT
trap 'exit 1' INT TERM
for p in "${paths[@]}"; do
  f=${p##*/}
  case $f in
    s2portal|*.sh) mode=0755 ;;
    install.conf) mode=0600 ;;
    *) mode=0644 ;;
  esac
  atomic_copy "$tmp/$f" "$p" "$mode"
done
"${ctl[@]}" daemon-reload
"${ctl[@]}" enable "$app"
"${ctl[@]}" restart "$app"
socket=()
if [[ -n $tunnel ]]; then socket=(--unix-socket /run/sub2-personal/portal.sock); fi
ready() {
  "${http[@]}" "${socket[@]}" -H "Host: $h" -f "$gateway/self/healthz" | grep -F '"ok"' >/dev/null
}
for i in {1..50}; do
  if ready 2>/dev/null; then break; fi
  sleep .1
done
ready
if [[ -n $tunnel ]]; then
  "${ctl[@]}" enable "$edge"
  if ((running[$edge])); then
    if ((xff)); then
      replace_table "$dst/personal.nft"
      rules_changed=1
    fi
    reload=1
    reload_edge
  else
    "${ctl[@]}" start "$edge"
  fi
  http=(runuser -u "$tunnel" -- "${http[@]}")
  gateway=$up
  ip_mode_ready() {
    local headers
    headers=$("${http[@]}" -f -H "Host: $h" -D - -o /dev/null "$gateway/self/healthz") || return 1
    if grep -qi '^X-Sub2-Personal-IP-Mode: strict-xff' <<< "$headers"; then
      ((xff == 1))
    else
      ((xff == 0))
    fi
  }
  for i in {1..40}; do
    if ip_mode_ready 2>/dev/null; then break; fi
    sleep .15
  done
  ip_mode_ready || die 'Caddy did not load the requested client IP mode.'
  if ((reload && prior_xff && !xff)); then
    replace_table "$dst/personal.nft"
    rules_changed=1
  fi
  echo "Verified tunnel XFF mode = $xff"
fi
has_sidebar() {
  "${http[@]}" -f -H "Host: $h" -H 'Accept: text/html' "$gateway/" | grep -F '/self/sidebar.js' >/dev/null
}
for site in "${sites[@]}"; do
  h=${site#*://}
  for i in {1..30}; do
    if has_sidebar 2>/dev/null; then break; fi
    sleep .2
  done
  has_sidebar || die "Sidebar missing for $h"
  "${http[@]}" -f -H "Host: $h" "$gateway/self/healthz" | grep -F '"ok"' >/dev/null
  code=$("${http[@]}" -H "Host: $h" "${status[@]}" "$gateway/v1/models")
  [[ $code == "${baseline[$h]}" ]] || die "Model status changed for $h"
  echo "$h  sidebar OK  service OK  /v1/models $code"
done
trap - EXIT INT TERM
rm -rf -- "$tmp"
echo "Installed in $dst. Member state in $state."
if [[ -z $tunnel ]]; then echo "Point your existing reverse proxy at $gateway and preserve Host."; fi
