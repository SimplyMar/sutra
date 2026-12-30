#!/usr/bin/env bash
# Run with bash scripts/test_restore_drill.sh. No database or bucket required.
set -euo pipefail
drill="$(cd "$(dirname "$0")" && pwd)/restore-drill.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export PATH="$tmp:$PATH" SUTRA_DATABASE_URL=test SUTRA_GCS_BUCKET=test
unset METRICS_URL SUTRA_BIN

cat >sutra <<'EOF'
#!/usr/bin/env bash
case "$RESULT" in
  offline) echo "connection refused" >&2; exit 1 ;;
  missing|mixed) missing='[
    {}
  ]'; errors=0; code=1; if [[ $RESULT == mixed ]]; then errors=1; fi ;;
  bucket) missing=null; errors=1; code=2 ;;
  wrapped) missing=null; errors=1; code=1 ;;
  clean) missing=null; errors=0; code=0 ;;
  *) exit 3 ;;
esac
printf '{\n  "Refs": 1,\n  "Objects": 1,\n  "Missing": %s,\n  "Errors": %s\n}\n' "$missing" "$errors"
exit "$code"
EOF
cat >curl <<'EOF'
#!/usr/bin/env bash
echo 'sutra_payload_gc_mode{mode="on"} 1'
printf '%1048576s\n' ''
EOF
chmod +x sutra curl

failed=0
check() {
  local result=$1 want=$2 message=$3 code=0
  shift 3
  RESULT=$result bash "$drill" -out report.json "$@" 2>log || code=$?
  if [[ $code != "$want" ]] || ! grep -Fq "$message" log; then
    echo "Expected $result $* to exit $want with '$message', got $code:" >&2
    cat log >&2
    failed=1
  fi
}

check clean 0 "OK"
check missing 1 "MISSING objects"
check mixed 1 "MISSING objects"
check offline 2 "verify-payloads failed"
check bucket 2 "bucket errors"
check wrapped 2 "bucket errors"
check clean 2 "usage:" -ns
check clean 2 "usage:" -out
check clean 2 "usage:" -ns -out another.json
SUTRA_DATABASE_URL='' check clean 2 "set SUTRA_DATABASE_URL"
SUTRA_GCS_BUCKET='' check clean 2 "set SUTRA_GCS_BUCKET"
METRICS_URL=http://example.invalid/metrics check clean 2 "cleanup is ON"
exit "$failed"
