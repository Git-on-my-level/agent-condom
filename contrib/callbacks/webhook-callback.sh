#!/bin/sh
# Relay the callback payload unchanged to a receiver.
set -eu
url=${ACDM_CALLBACK_URL:-${1-}}
case "$url" in https://*|http://*) ;; *) exit 11 ;; esac

payload=$(cat)
id=$(printf '%s' "$payload" | jq -er '.callback_id | strings | select(length > 0)') || exit 11
case "$id" in *[!a-zA-Z0-9._:-]*) exit 11 ;; esac

code=$(printf '%s' "$payload" | curl --silent --output /dev/null --write-out '%{http_code}' \
    --header 'Content-Type: application/json' --header "Idempotency-Key: $id" \
    --data-binary @- --url "$url") || exit 10
case "$code" in
    2??) exit 0 ;;
    408|429|5??) exit 10 ;;
    *) exit 11 ;;
esac
