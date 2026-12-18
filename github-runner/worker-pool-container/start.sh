#!/usr/bin/env bash
# Copyright 2025 Google LLC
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

# [START cloudrun_github_worker_pool_start]
set -euo pipefail

if [[ -z "${GITHUB_REPO:-}" ]]; then
  echo "error: GITHUB_REPO is required (expected owner/repo)." >&2
  exit 1
fi

if [[ -z "${GITHUB_TOKEN:-}" ]]; then
  echo "error: GITHUB_TOKEN is required." >&2
  exit 1
fi

# Reject whitespace and control characters before sending GITHUB_TOKEN via curl.
if (export LC_ALL=C && [[ "${GITHUB_TOKEN}" == *[[:space:][:cntrl:]]* ]]); then
  echo "error: GITHUB_TOKEN must not contain whitespace or control characters." >&2
  exit 1
fi

# Validate owner/repo under the C locale to prevent path traversal.
is_valid_repo() {
  local repo="$1"
  local repo_name="${repo#*/}"
  local pattern='^[A-Za-z0-9]([A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$'

  if [[ "${repo}" == *$'\r'* || "${repo}" == *$'\n'* ]]; then
    return 1
  fi
  if [[ "${repo_name}" == "." || "${repo_name}" == ".." ]]; then
    return 1
  fi

  (export LC_ALL=C && [[ "${repo}" =~ ${pattern} ]])
}

if ! is_valid_repo "${GITHUB_REPO}"; then
  echo "error: invalid GITHUB_REPO; expected owner/repo." >&2
  exit 1
fi

cd /home/runner

GITHUB_REPO_URL="https://github.com/${GITHUB_REPO}"
RUNNER_PREFIX="cloud-run-worker"
RUNNER_SUFFIX="$(od -An -tx1 -N6 /dev/urandom | tr -d '[:space:]')"
RUNNER_NAME="${RUNNER_PREFIX}-${RUNNER_SUFFIX}"

# Exchange the access token over stdin so it stays out of process arguments.
if ! REG_TOKEN="$(
  printf 'Authorization: Bearer %s\n' "${GITHUB_TOKEN}" \
    | curl -fsS --proto '=https' --tlsv1.2 --connect-timeout 10 --max-time 30 -X POST \
      -H "Accept: application/vnd.github+json" \
      -H "X-GitHub-Api-Version: 2022-11-28" \
      -H @- \
      "https://api.github.com/repos/${GITHUB_REPO}/actions/runners/registration-token" \
    | jq -er '.token | select(type == "string" and length > 0)'
)"; then
  echo "error: failed to retrieve a registration token for ${GITHUB_REPO}." >&2
  exit 1
fi

unset GITHUB_TOKEN GH_TOKEN

# Pass the short-lived registration token through the environment instead of argv.
echo "Configuring ephemeral runner ${RUNNER_NAME} for ${GITHUB_REPO_URL}"
ACTIONS_RUNNER_INPUT_TOKEN="${REG_TOKEN}" ./config.sh \
  --unattended \
  --url "${GITHUB_REPO_URL}" \
  --name "${RUNNER_NAME}" \
  --ephemeral \
  --disableupdate

unset REG_TOKEN ACTIONS_RUNNER_INPUT_TOKEN

# Replace PID 1 so token variables do not remain in /proc/1/environ.
exec env \
  -u GITHUB_TOKEN \
  -u GH_TOKEN \
  -u REG_TOKEN \
  -u ACTIONS_RUNNER_INPUT_TOKEN \
  RUNNER_MANUALLY_TRAP_SIG=1 \
  ./run.sh
# [END cloudrun_github_worker_pool_start]
