#!/bin/sh
printf '%s\n' "$*"
case "$1" in
  bootstrap) exit "$BOOTSTRAP_STATUS" ;;
  bootout) exit "$BOOTOUT_STATUS" ;;
  print)
    echo '  state = running'
    echo '  pid = 317'
    echo '  environment = secret'
    ;;
esac
