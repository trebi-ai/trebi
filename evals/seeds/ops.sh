#!/usr/bin/env bash
set -euo pipefail
trebi workspace create --name ops --mkdir --admin eval@example.com --use "$EVAL_WORKDIR/ops"
