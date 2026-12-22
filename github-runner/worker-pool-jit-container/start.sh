#!/usr/bin/env bash
# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#      http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# [START cloudrun_github_worker_pool_jit_start]
set -euo pipefail

if [[ -z "${JIT_BROKER_URL:-}" ]]; then
  echo "error: JIT_BROKER_URL is required (expected https://<service>.run.app)." >&2
  exit 1
fi

# Validate JIT_BROKER_URL under the C locale to prevent injection or non-HTTPS calls.
is_valid_broker_url() {
  local broker_url="$1"
  local pattern='^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/([A-Za-z0-9._~/-]*))?$'

  if [[ "${broker_url}" == *$'\r'* || "${broker_url}" == *$'\n'* ]]; then
    return 1
  fi
  if (export LC_ALL=C && [[ "${broker_url}" == *[[:space:][:cntrl:]]* ]]); then
    return 1
  fi

  (export LC_ALL=C && [[ "${broker_url}" =~ ${pattern} ]])
}

if ! is_valid_broker_url "${JIT_BROKER_URL}"; then
  echo "error: invalid JIT_BROKER_URL; expected an https:// URL without query or whitespace." >&2
  exit 1
fi

cd /home/runner || exit 1

BROKER_BASE="${JIT_BROKER_URL%/}"
METADATA_URL="http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=${BROKER_BASE}"

if ! ID_TOKEN="$(
  curl -fsS --connect-timeout 5 --max-time 15 \
    -H "Metadata-Flavor: Google" \
    "${METADATA_URL}"
)"; then
  echo "error: failed to retrieve OIDC identity token from metadata server." >&2
  exit 1
fi

if [[ -z "${ID_TOKEN}" ]] || (export LC_ALL=C && [[ "${ID_TOKEN}" == *[[:space:][:cntrl:]]* ]]); then
  echo "error: metadata server returned an invalid OIDC identity token." >&2
  exit 1
fi

# Pass the OIDC token over stdin so it stays out of process arguments, and keep
# the response in memory while still surfacing HTTP error diagnostics on failure.
if ! RAW_RESPONSE="$(
  printf 'Authorization: Bearer %s\n' "${ID_TOKEN}" \
    | curl -sS --proto '=https' --tlsv1.2 --connect-timeout 10 --max-time 30 \
      -w '\n%{http_code}' \
      -X POST \
      -H "Content-Type: application/json" \
      -H @- \
      "${BROKER_BASE}/jit-config"
)"; then
  unset ID_TOKEN
  echo "error: failed to communicate with JIT broker." >&2
  exit 1
fi

unset ID_TOKEN

HTTP_CODE="${RAW_RESPONSE##*$'\n'}"
RESPONSE="${RAW_RESPONSE%$'\n'*}"
unset RAW_RESPONSE

if [[ "${HTTP_CODE}" != "200" ]]; then
  ERR_DETAIL="${RESPONSE:0:256}"
  unset RESPONSE
  echo "error: JIT broker returned HTTP ${HTTP_CODE}: ${ERR_DETAIL}" >&2
  exit 1
fi

if ! RUNNER_NAME="$(printf '%s' "${RESPONSE}" | jq -er '.runner_name | select(type == "string" and length > 0)')" \
  || ! ENCODED_JIT_CONFIG="$(printf '%s' "${RESPONSE}" | jq -er '.encoded_jit_config | select(type == "string" and length > 0)')"; then
  unset RESPONSE
  echo "error: JIT broker response is missing or invalid 'runner_name' or 'encoded_jit_config'." >&2
  exit 1
fi
unset RESPONSE

if (export LC_ALL=C && [[ "${ENCODED_JIT_CONFIG}" == *[[:space:][:cntrl:]]* ]]); then
  echo "error: JIT broker returned an invalid encoded_jit_config." >&2
  exit 1
fi

echo "Starting ephemeral JIT runner ${RUNNER_NAME}"

# Replace PID 1 and pass JIT config via ACTIONS_RUNNER_INPUT_JITCONFIG so it
# stays out of argv; Runner.Listener consumes and clears it before running jobs.
exec env \
  -u JIT_BROKER_URL \
  -u BROKER_BASE \
  -u METADATA_URL \
  -u ID_TOKEN \
  -u RAW_RESPONSE \
  -u HTTP_CODE \
  -u RESPONSE \
  -u ENCODED_JIT_CONFIG \
  RUNNER_MANUALLY_TRAP_SIG=1 \
  ACTIONS_RUNNER_INPUT_JITCONFIG="${ENCODED_JIT_CONFIG}" \
  ./run.sh
# [END cloudrun_github_worker_pool_jit_start]
