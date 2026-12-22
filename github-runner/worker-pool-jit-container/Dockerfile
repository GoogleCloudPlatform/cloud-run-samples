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

# [START cloudrun_github_worker_pool_jit_dockerfile]
FROM ghcr.io/actions/actions-runner:2.339.1

WORKDIR /home/runner

# Remove passwordless sudo and extra groups, and keep the entrypoint root-owned.
# Ubuntu's sudo package refuses removal without SUDO_FORCE_REMOVE when root has
# no password.
USER root
COPY start.sh /usr/local/bin/start.sh
RUN apt-get update && apt-get install -y --no-install-recommends jq \
    && SUDO_FORCE_REMOVE=yes apt-get purge -y sudo \
    && rm -rf /var/lib/apt/lists/* /etc/sudoers /etc/sudoers.d \
    && case " $(id -nG runner) " in *" sudo "*) deluser runner sudo ;; esac \
    && case " $(id -nG runner) " in *" docker "*) deluser runner docker ;; esac \
    && chmod 0700 /home/runner \
    && chown root:root /usr/local/bin/start.sh \
    && chmod 0755 /usr/local/bin/start.sh

# Drop back to the runner user (UID 1001) and use exec form so the entrypoint
# is PID 1.
USER 1001
ENTRYPOINT ["/usr/local/bin/start.sh"]
# [END cloudrun_github_worker_pool_jit_dockerfile]
