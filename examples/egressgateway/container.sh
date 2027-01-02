# What the container runs, in an image that knows nothing of the gateway.
api=https://api.example.com:$PORT

echo "== 1. allowed: a request and a git clone, with no proxy settings"
curl -sS --max-time 30 "$api/items"
echo "trusted through CURL_CA_BUNDLE=$CURL_CA_BUNDLE GIT_SSL_CAINFO=$GIT_SSL_CAINFO"
curl -sSv --max-time 30 -o /dev/null "$api/items" 2>&1 | grep 'issuer:'
git clone -q "https://git.example.com:$PORT/demo.git" /tmp/demo && cat /tmp/demo/README

echo "== 2. a forbidden host"
curl -sS --max-time 30 http://forbidden.example.com/
echo
curl -sS --max-time 30 "https://forbidden.example.com:$PORT/"
echo

echo "== 3. ignoring everything"
curl -sS --noproxy '*' --connect-timeout 5 --max-time 10 https://192.0.2.1/ || echo "direct to an address: curl exit $?"
if (echo query >/dev/udp/192.0.2.53/53) 2>/dev/null; then
  echo "own DNS server: a datagram was sent"
else
  echo "own DNS server: unreachable"
fi
curl -sS --connect-timeout 5 --max-time 10 --doh-url https://192.0.2.53/dns-query "$api/items" ||
  echo "own DNS over HTTPS: curl exit $?"

echo "== 4. a write waits for an approval: approve it on the page"
for attempt in $(seq 1 120); do
  answer=$(curl -sS --max-time 30 -d one "$api/items")
  case $answer in
  *approval_required*) [ "$attempt" = 1 ] && echo "$answer" ;;
  *)
    echo "$answer"
    break
    ;;
  esac
  sleep 3
done

echo "== 5. a stream stays open: revoke the container on the page to cut it"
curl -sSN "https://events.example.com:$PORT/events" | {
  read -r first && echo "stream open: $first"
  while read -r _; do :; done
}
echo "stream ended: curl exit ${PIPESTATUS[0]}"
curl -sS --max-time 10 "$api/items" || echo "after that: curl exit $?"
echo "== done"
