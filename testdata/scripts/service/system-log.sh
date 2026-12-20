#!/bin/sh
case "$1" in
  help)
    echo "$LOG_HELP" >&2
    exit 64
    ;;
  emit)
    echo "$*" >> "$HOME/events"
    exit 1
    ;;
  *) printf '%s\n' "$*" ;;
esac
