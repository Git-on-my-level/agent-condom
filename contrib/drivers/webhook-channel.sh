#!/bin/sh
# Outbound-only webhook channel. See contrib/README.md for the contract.
set -eu

verb=${1-}
case "$verb" in
    find) printf '%s\n' '{"handle":null}'; exit 0 ;;
    open_count) printf '%s\n' '{"open":0}'; exit 0 ;;
    poll) printf '%s\n' '{"results":{}}'; exit 0 ;;
    deliver|withdraw) ;;
    *) exit 11 ;;
esac

input=$(cat)
url=${ACDM_WEBHOOK_URL:-$(printf '%s' "$input" | jq -r '.options.url // empty')}
format=$(printf '%s' "$input" | jq -r '.options.format // "json"')
case "$url" in
    https://*|http://*) ;;
    *) exit 11 ;;
esac
case "$verb" in
    deliver) id=$(printf '%s' "$input" | jq -er '.delivery_id | strings | select(length > 0)') || exit 11 ;;
    withdraw) id=$(printf '%s' "$input" | jq -er '.handle | strings | select(length > 0)') || exit 11 ;;
esac

# The ID also becomes an HTTP header. Reject control characters in it.
case "$id" in *[!a-zA-Z0-9._:-]*) exit 11 ;; esac

payload=$(printf '%s' "$input" | jq -ce --arg verb "$verb" --arg format "$format" --arg id "$id" '
    (if $verb == "withdraw" then "Decision request " + $id + " withdrawn. " + (.reason // "")
     else [.rendered_packet, .envelope.question] | map(select(type == "string" and length > 0)) | first // "" end) as $text
    | if $format == "slack" then {text: $text}
      elif $format == "discord" then {content: $text, allowed_mentions: {parse: []}}
      elif $format == "telegram" then {chat_id: (.options.chat_id // error("chat_id required")), text: $text}
      elif $format == "json" then {verb: $verb, delivery_id: $id, text: $text}
      else error("unknown webhook format") end
') || exit 11

code=$(printf '%s' "$payload" | curl --silent --output /dev/null --write-out '%{http_code}' \
    --header 'Content-Type: application/json' --header "Idempotency-Key: $id:$verb" \
    --data-binary @- --url "$url") || exit 10
case "$code" in
    2??)
        if [ "$verb" = "deliver" ]; then
            jq -cn --arg handle "$id" '{status:"delivered",handle:$handle}'
        else
            printf '%s\n' '{"ok":true}'
        fi ;;
    408|429|5??) exit 10 ;;
    *) exit 11 ;;
esac
