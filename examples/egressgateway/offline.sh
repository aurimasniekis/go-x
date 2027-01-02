# What the container without a network runs, in the same ordinary image.
echo "IPv4 routes: $(tail -n +2 /proc/net/route | wc -l)"
for second in 1 2 3; do
  echo "working: $second"
  sleep 1
done
curl -sS --max-time 5 https://192.0.2.1/ || echo "an address: curl exit $?"
curl -sS --max-time 5 https://api.example.com/ || echo "a name: curl exit $?"
echo "== done"
