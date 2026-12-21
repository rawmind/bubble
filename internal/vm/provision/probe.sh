#!/bin/bash
set -eux -o pipefail

TIMEOUT=1800s

if ! timeout "$TIMEOUT" bash -c 'until test -f /var/lib/bubble/.setup-complete; do test ! -f /var/lib/bubble/.setup-failed || exit 1; sleep 3; done'; then
  echo >&2 "bubble first-run provisioning did not finish in time"
  exit 1
fi
