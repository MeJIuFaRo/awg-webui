#!/bin/sh
set -eu
# The Amnezia app imports a whole file through process substitution. Only
# the panel agent may reconcile the projected file with the real device.
if [ "$#" -eq 3 ] && [ "$1" = syncconf ] && [ "$2" = awg0 ]; then
    case "$3" in
        /dev/fd/[0-9]*|/proc/self/fd/[0-9]*)
            exec /app native-sync < "$3"
        ;;
    esac
fi
exec /usr/bin/awg "$@"
