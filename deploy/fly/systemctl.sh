#!/bin/sh
# Tyle z systemctl, ile potrzebuje instalator aktualizacji (internal/update/apply.go).
pid=/run/junk-db.pid
case "$1" in
daemon-reload) ;;
restart)
  old=$(cat "$pid" 2>/dev/null); [ -z "$old" ] || kill "$old" 2>/dev/null
  i=0
  while [ $i -lt 90 ]; do
    now=$(cat "$pid" 2>/dev/null)
    [ -z "$now" ] || [ "$now" = "$old" ] || exit 0
    [ $i != 60 ] || kill -9 "$old" 2>/dev/null
    i=$((i + 1)); sleep 1
  done
  echo "program nie wstał"; exit 1;;
show)
  now=$(cat "$pid" 2>/dev/null)
  if [ -n "$now" ] && kill -0 "$now" 2>/dev/null; then echo ActiveState=active; else echo ActiveState=inactive; fi
  echo "MainPID=${now:-0}";;
*) echo "nieobsługiwane: $1"; exit 1;;
esac
