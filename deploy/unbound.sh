#!/bin/bash
# Keep the upstream initialization and replace only its final daemon invocation.
set -e
/bin/bash /usr/local/lib/awg-unbound-setup.sh

conf=/opt/unbound/etc/unbound/unbound.conf
sock=/opt/unbound/etc/unbound/var/awg-log.sock
ctl=/opt/unbound/sbin/unbound-control
policy=/run/awg-logging/levels.json
sed -i '/^    control-enable: no/c\    control-enable: yes\n    control-use-cert: no\n    control-interface: /opt/unbound/etc/unbound/var/awg-log.sock' "$conf"
grep -q "^    control-interface: $sock" "$conf"
/opt/unbound/sbin/unbound-checkconf "$conf" >/dev/null

# Keep control local to the resolver's chroot. Only emit aggregate statistics.
read_levels() {
  levels='"WARNING","ERROR"'
  if [[ -r "$policy" ]]; then levels=$(<"$policy"); fi
}
watch_levels() {
  local active=-1 next=0 n
  while sleep 1; do
    [[ -S "$sock" ]] || continue
    read_levels
    n=0
    if [[ "$levels" == *'"DEBUG"'* ]]; then n=2
    elif [[ "$levels" == *'"INFO"'* ]]; then n=1; fi
    if [[ "$n" != "$active" ]]; then
      if ! timeout 3 "$ctl" -q -c "$conf" verbosity "$n" 2>/dev/null; then
        if [[ "$active" != -2 ]]; then echo "ERROR Unbound verbosity update failed" >&2; fi
        active=-2
        continue
      fi
      active=$n
      next=0
      if [[ "$levels" == *'"INFO"'* ]]; then echo "INFO Unbound verbosity=$n" >&2; fi
    fi
    if (( n == 2 && SECONDS >= next )); then
      next=$((SECONDS+30))
      timeout 3 "$ctl" -c "$conf" stats_noreset 2>/dev/null | awk -F= '
        /^total[.]num[.](queries|cachehits|cachemiss|recursivereplies)=/ && $2 ~ /^[0-9]+$/ { a[$1]=$2 }
        END { if ("total.num.queries" in a)
          printf "DEBUG Unbound queries=%d hits=%d misses=%d replies=%d\n", a["total.num.queries"], a["total.num.cachehits"], a["total.num.cachemiss"], a["total.num.recursivereplies"]
        }' >&2
    fi
  done
}

watch_levels &
# Never forward raw DNS traces or query names to the Docker log driver.
exec /opt/unbound/sbin/unbound -dd -c "$conf" 2> >(
  while IFS= read -r line; do
    case "$line" in
      *" fatal error: "*|*" error: "*) level=ERROR ;;
      *" warning: "*) level=WARNING ;;
      *) continue ;;
    esac
    read_levels
    if [[ "$levels" == *"$level"* ]]; then
      case "$line" in
        *"bind "*) cause="socket bind" ;;
        *"certificate"*|*"ssl"*|*"TLS"*) cause=TLS ;;
        *"permission denied"*|*"Permission denied"*) cause=permissions ;;
        *"trust anchor"*) cause=DNSSEC ;;
        *) cause=resolver ;;
      esac
      echo "$level Unbound: $cause" >&2
    fi
  done
)
