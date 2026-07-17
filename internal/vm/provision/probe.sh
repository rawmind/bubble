#!/bin/bash
set -eux -o pipefail

if ! timeout 300s bash -c 'until test -f /var/lib/bubble/.setup-complete; do sleep 3; done'; then
  echo >&2 "bubble first-run provisioning did not finish in time"
  exit 1
fi
